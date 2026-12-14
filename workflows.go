package main

import "fmt"

// ComfyUI API graphs for the PC's picture models, taken node for node from testdata/image-bench.py
// (measured on the RTX 4060). The Mac's Qwen-Image graph is in comfy.go.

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

// workflowGraph builds the graph for a registry image model's Workflow.
func workflowGraph(workflow, prompt string, w, h, steps int, seed int64) (map[string]any, error) {
	switch workflow {
	case "klein":
		return kleinGraph(prompt, w, h, steps, seed), nil
	case "zimage":
		return zimageGraph(prompt, w, h, steps, seed), nil
	}
	return nil, fmt.Errorf("unknown workflow %q", workflow)
}
