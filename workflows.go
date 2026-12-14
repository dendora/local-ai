package main

import "fmt"

type node = map[string]any

// ComfyUI API graphs for the picture models. klein and zimage are taken node for node from testdata/image-bench.py
// (measured on an RTX 4060); qwen-image is the Mac's graph.

func kleinGraph(prompt string, w, h, steps int, seed int64) map[string]any {
	link := func(id string) []any { return []any{id, 0} }
	return map[string]any{
		"unet":    node{"class_type": "UnetLoaderGGUF", "inputs": node{"unet_name": "flux-2-klein-4b-Q8_0.gguf"}},
		"clip":    node{"class_type": "CLIPLoader", "inputs": node{"clip_name": "qwen_3_4b.safetensors", "type": "flux2", "device": "default"}},
		"vae":     node{"class_type": "VAELoader", "inputs": node{"vae_name": "flux2-vae.safetensors"}},
		"pos":     node{"class_type": "CLIPTextEncode", "inputs": node{"text": prompt, "clip": link("clip")}},
		"neg":     node{"class_type": "ConditioningZeroOut", "inputs": node{"conditioning": link("pos")}},
		"guider":  node{"class_type": "CFGGuider", "inputs": node{"cfg": 1, "model": link("unet"), "positive": link("pos"), "negative": link("neg")}},
		"sampler": node{"class_type": "KSamplerSelect", "inputs": node{"sampler_name": "euler"}},
		"sched":   node{"class_type": "Flux2Scheduler", "inputs": node{"steps": steps, "width": w, "height": h}},
		"noise":   node{"class_type": "RandomNoise", "inputs": node{"noise_seed": seed}},
		"lat":     node{"class_type": "EmptyFlux2LatentImage", "inputs": node{"width": w, "height": h, "batch_size": 1}},
		"sca": node{"class_type": "SamplerCustomAdvanced", "inputs": node{"noise": link("noise"), "guider": link("guider"), "sampler": link("sampler"),
			"sigmas": link("sched"), "latent_image": link("lat")}},
		"dec":  node{"class_type": "VAEDecode", "inputs": node{"samples": link("sca"), "vae": link("vae")}},
		"save": node{"class_type": "SaveImage", "inputs": node{"filename_prefix": "lai-klein", "images": link("dec")}},
	}
}

func zimageGraph(prompt string, w, h, steps int, seed int64) map[string]any {
	link := func(id string) []any { return []any{id, 0} }
	return map[string]any{
		"unet": node{"class_type": "UnetLoaderGGUF", "inputs": node{"unet_name": "z-image-turbo-Q5_K_M.gguf"}},
		"clip": node{"class_type": "CLIPLoader", "inputs": node{"clip_name": "qwen_3_4b.safetensors", "type": "lumina2", "device": "default"}},
		"vae":  node{"class_type": "VAELoader", "inputs": node{"vae_name": "ae.safetensors"}},
		"pos":  node{"class_type": "CLIPTextEncode", "inputs": node{"text": prompt, "clip": link("clip")}},
		"neg":  node{"class_type": "ConditioningZeroOut", "inputs": node{"conditioning": link("pos")}},
		"lat":  node{"class_type": "EmptySD3LatentImage", "inputs": node{"width": w, "height": h, "batch_size": 1}},
		"ms":   node{"class_type": "ModelSamplingAuraFlow", "inputs": node{"shift": 3, "model": link("unet")}},
		"ks": node{"class_type": "KSampler", "inputs": node{"seed": seed, "steps": steps, "cfg": 1, "sampler_name": "res_multistep", "scheduler": "simple", "denoise": 1,
			"model": link("ms"), "positive": link("pos"), "negative": link("neg"), "latent_image": link("lat")}},
		"dec":  node{"class_type": "VAEDecode", "inputs": node{"samples": link("ks"), "vae": link("vae")}},
		"save": node{"class_type": "SaveImage", "inputs": node{"filename_prefix": "lai-zimage", "images": link("dec")}},
	}
}

// qwenImageGraph is the ComfyUI API graph for Qwen-Image 2.1 (the Mac server's model; same as the old qimg.py).
func qwenImageGraph(prompt string, w, h, steps int, seed int64) map[string]any {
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

// workflowGraph builds the graph for a registry image model's Workflow.
func workflowGraph(workflow, prompt string, w, h, steps int, seed int64) (map[string]any, error) {
	switch workflow {
	case "qwen-image":
		return qwenImageGraph(prompt, w, h, steps, seed), nil
	case "klein":
		return kleinGraph(prompt, w, h, steps, seed), nil
	case "zimage":
		return zimageGraph(prompt, w, h, steps, seed), nil
	}
	return nil, fmt.Errorf("unknown workflow %q", workflow)
}
