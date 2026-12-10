package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"path/filepath"
	"time"
)

const comfyURL = "http://127.0.0.1:8188"

type node = map[string]any

// graph is the ComfyUI API graph for Qwen-Image 2.1 (same as qimg.py).
func graph(prompt string, w, h, steps int, seed int64) map[string]any {
	link := func(id string) []any { return []any{id, 0} }
	return map[string]any{
		"1": node{"class_type": "UnetLoaderGGUF", "inputs": node{"unet_name": "qwen-image-2.1-uncensored-omni-Q4_K_M.gguf"}},
		"2": node{"class_type": "LoraLoaderBypassModelOnly", "inputs": node{"model": link("1"), "lora_name": "chatrlabs-omni-turbo-4step-fp32.safetensors", "strength_model": 1.0}},
		"3": node{"class_type": "QwenImage21Cache", "inputs": node{"model": link("2"), "device": "auto", "dtype": "default"}},
		"4": node{"class_type": "ModelSamplingFlux", "inputs": node{"model": link("3"), "max_shift": 0.6935483870967742, "base_shift": 0.5, "width": w, "height": h}},
		"5": node{"class_type": "CLIPLoader", "inputs": node{"clip_name": "qwen3vl_8b_w4a8.safetensors", "type": "qwen_image", "device": "default"}},
		"6": node{"class_type": "TextEncodeQwenImage21", "inputs": node{"clip": link("5"), "prompt": prompt, "negative_prompt": "", "resolution": max(w, h)}},
		"7": node{"class_type": "EmptyLatentImage", "inputs": node{"width": w, "height": h, "batch_size": 1}},
		"8": node{"class_type": "KSampler", "inputs": node{"model": link("4"), "positive": link("6"), "negative": []any{"6", 1}, "latent_image": link("7"),
			"seed": seed, "steps": steps, "cfg": 1.0, "sampler_name": "euler", "scheduler": "simple", "denoise": 1.0}},
		"9":  node{"class_type": "VAELoader", "inputs": node{"vae_name": "qwen_image_2.1_vae_bf16.safetensors"}},
		"10": node{"class_type": "VAEDecode", "inputs": node{"samples": link("8"), "vae": link("9")}},
		"11": node{"class_type": "SaveImage", "inputs": node{"images": link("10"), "filename_prefix": "qimg"}},
	}
}

var errComfyDown = fmt.Errorf("ComfyUI isn't running: start lai image")

var comfyClient = &http.Client{Timeout: 30 * time.Second}

func comfyCall(path string, data any) (map[string]any, error) {
	req, err := http.NewRequest("GET", comfyURL+path, nil)
	if data != nil {
		body, _ := json.Marshal(data)
		req, err = http.NewRequest("POST", comfyURL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	if err != nil {
		return nil, err
	}
	resp, err := comfyClient.Do(req)
	if err != nil {
		return nil, errComfyDown
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("ComfyUI %s: HTTP %d, bad JSON", path, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("ComfyUI %s: HTTP %d: %.800s", path, resp.StatusCode, fmt.Sprint(out))
	}
	return out, nil
}

// generate runs one image and returns its path, the seconds taken and the seed used.
// seed < 0 means random.
func generate(outDir, prompt string, w, h, steps int, seed int64) (string, float64, int64, error) {
	if seed < 0 {
		seed = rand.Int63n(1<<31 + 1)
	}
	t0 := time.Now()
	res, err := comfyCall("/prompt", map[string]any{"prompt": graph(prompt, w, h, steps, seed)})
	if err != nil {
		return "", 0, 0, err
	}
	pid, _ := res["prompt_id"].(string)
	for {
		hist, err := comfyCall("/history/"+pid, nil)
		if err != nil {
			return "", 0, 0, err
		}
		if entry, ok := hist[pid].(map[string]any); ok {
			status, _ := entry["status"].(map[string]any)
			if status["status_str"] == "error" {
				msg, _ := json.Marshal(status["messages"])
				if len(msg) > 800 {
					msg = msg[len(msg)-800:]
				}
				return "", 0, 0, fmt.Errorf("%s", msg)
			}
			if status["completed"] == true {
				file, err := outputFile(outDir, entry)
				return file, time.Since(t0).Seconds(), seed, err
			}
		}
		time.Sleep(time.Second)
	}
}

func outputFile(outDir string, entry map[string]any) (string, error) {
	outputs, _ := entry["outputs"].(map[string]any)
	n, _ := outputs["11"].(map[string]any)
	imgs, _ := n["images"].([]any)
	if len(imgs) == 0 {
		return "", fmt.Errorf("ComfyUI finished without an image")
	}
	img, _ := imgs[0].(map[string]any)
	sub, _ := img["subfolder"].(string)
	name, _ := img["filename"].(string)
	return filepath.Join(outDir, sub, name), nil
}

// imageOutputDir is where ComfyUI saves images.
func imageOutputDir(im Image) string { return filepath.Join(im.Home, "output") }
