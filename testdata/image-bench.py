import json, subprocess, sys, threading, time, urllib.request, copy

URL = "http://127.0.0.1:15242"
PROMPT = "A red fox standing in fresh snow at dawn, soft golden light, shallow depth of field, photorealistic"

def zimage(seed, w=1024, h=1024):
    return {
        "unet": {"class_type": "UnetLoaderGGUF", "inputs": {"unet_name": "z-image-turbo-Q5_K_M.gguf"}},
        "clip": {"class_type": "CLIPLoader", "inputs": {"clip_name": "qwen_3_4b.safetensors", "type": "lumina2", "device": "default"}},
        "vae": {"class_type": "VAELoader", "inputs": {"vae_name": "ae.safetensors"}},
        "pos": {"class_type": "CLIPTextEncode", "inputs": {"text": PROMPT, "clip": ["clip", 0]}},
        "neg": {"class_type": "ConditioningZeroOut", "inputs": {"conditioning": ["pos", 0]}},
        "lat": {"class_type": "EmptySD3LatentImage", "inputs": {"width": w, "height": h, "batch_size": 1}},
        "ms": {"class_type": "ModelSamplingAuraFlow", "inputs": {"shift": 3, "model": ["unet", 0]}},
        "ks": {"class_type": "KSampler", "inputs": {"seed": seed, "steps": 8, "cfg": 1, "sampler_name": "res_multistep", "scheduler": "simple", "denoise": 1,
                "model": ["ms", 0], "positive": ["pos", 0], "negative": ["neg", 0], "latent_image": ["lat", 0]}},
        "dec": {"class_type": "VAEDecode", "inputs": {"samples": ["ks", 0], "vae": ["vae", 0]}},
        "save": {"class_type": "SaveImage", "inputs": {"filename_prefix": "bench-zimage", "images": ["dec", 0]}},
    }

def klein(seed, w=1024, h=1024):
    return {
        "unet": {"class_type": "UnetLoaderGGUF", "inputs": {"unet_name": "flux-2-klein-4b-Q8_0.gguf"}},
        "clip": {"class_type": "CLIPLoader", "inputs": {"clip_name": "qwen_3_4b.safetensors", "type": "flux2", "device": "default"}},
        "vae": {"class_type": "VAELoader", "inputs": {"vae_name": "flux2-vae.safetensors"}},
        "pos": {"class_type": "CLIPTextEncode", "inputs": {"text": PROMPT, "clip": ["clip", 0]}},
        "neg": {"class_type": "ConditioningZeroOut", "inputs": {"conditioning": ["pos", 0]}},
        "guider": {"class_type": "CFGGuider", "inputs": {"cfg": 1, "model": ["unet", 0], "positive": ["pos", 0], "negative": ["neg", 0]}},
        "sampler": {"class_type": "KSamplerSelect", "inputs": {"sampler_name": "euler"}},
        "sched": {"class_type": "Flux2Scheduler", "inputs": {"steps": 4, "width": w, "height": h}},
        "noise": {"class_type": "RandomNoise", "inputs": {"noise_seed": seed}},
        "lat": {"class_type": "EmptyFlux2LatentImage", "inputs": {"width": w, "height": h, "batch_size": 1}},
        "sca": {"class_type": "SamplerCustomAdvanced", "inputs": {"noise": ["noise", 0], "guider": ["guider", 0], "sampler": ["sampler", 0], "sigmas": ["sched", 0], "latent_image": ["lat", 0]}},
        "dec": {"class_type": "VAEDecode", "inputs": {"samples": ["sca", 0], "vae": ["vae", 0]}},
        "save": {"class_type": "SaveImage", "inputs": {"filename_prefix": "bench-klein", "images": ["dec", 0]}},
    }

def post(path, body=None):
    req = urllib.request.Request(URL + path, data=json.dumps(body).encode() if body is not None else None, headers={"Content-Type": "application/json"})
    b = urllib.request.urlopen(req, timeout=30).read()
    return json.loads(b) if b.strip() else {}

peak = {"v": 0}
def sample(stop):
    while not stop.is_set():
        try:
            v = int(subprocess.check_output(["nvidia-smi", "--query-gpu=memory.used", "--format=csv,noheader,nounits"], text=True).split()[0])
            peak["v"] = max(peak["v"], v)
        except Exception:
            pass
        time.sleep(0.3)

def run(wf):
    pid = post("/prompt", {"prompt": wf})["prompt_id"]
    t = time.time()
    while True:
        h = post("/history/" + pid)
        if pid in h:
            st = h[pid]["status"]
            if st.get("status_str") != "success":
                raise SystemExit(json.dumps(st)[:1500])
            imgs = [i["filename"] for o in h[pid]["outputs"].values() for i in o.get("images", [])]
            return time.time() - t, imgs
        time.sleep(0.25)

which = sys.argv[1:] or ["zimage", "klein"]
for name in which:
    fn = {"zimage": zimage, "klein": klein}[name]
    post("/free", {"unload_models": True, "free_memory": True})
    time.sleep(2)
    for i, seed in enumerate([1, 2, 3]):
        peak["v"] = 0
        stop = threading.Event(); th = threading.Thread(target=sample, args=(stop,)); th.start()
        secs, imgs = run(fn(seed))
        stop.set(); th.join()
        print(f"{name} run {i+1}{' (cold, loads models)' if i == 0 else ''}: {secs:.1f} s, VRAM peak {peak['v']} MiB, {imgs}", flush=True)
