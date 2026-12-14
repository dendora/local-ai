package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ComfyUI for lai server on Windows and Linux (PLAN-image-pc.md). Portable code so the tests run on the Mac;
// only the setup steps' use is Windows-only.

// Pinned downloads: GitHub archives of a tag or commit, sha256 measured once.
const (
	uvVersion = "0.13.15"
	uvURL     = "https://github.com/astral-sh/uv/releases/download/" + uvVersion + "/uv-x86_64-pc-windows-msvc.zip"
	uvSHA     = "acd56d3aa1f34368c52f7f5d3230abdf3e17f43247c396c0096821f5219b5c6c"

	comfyTag    = "v0.48.0"
	comfyZipURL = "https://github.com/comfyanonymous/ComfyUI/archive/refs/tags/" + comfyTag + ".zip"
	comfyZipSHA = "2bfeb44861a0872d944feae0a508435fb708c5f28f3dc45f2999b994426ab68a"

	ggufCommit = "6ea2651e7df66d7585f6ffee804b20e92fb38b8a"
	ggufURL    = "https://github.com/city96/ComfyUI-GGUF/archive/" + ggufCommit + ".zip"
	ggufSHA    = "aad273a0b774684285b4496f6edff7e2293bd29d71ef89926d6861bfdf4947ac"

	torchIndex = "https://download.pytorch.org/whl/cu128"
	pyVersion  = "3.12"
)

// pcPaths are the places of the lai-managed ComfyUI install, all under %LOCALAPPDATA%\lai (no admin).
type pcPaths struct {
	home, root           string
	uv, pyDir            string // uv.exe and the Python builds uv downloads
	venv, python         string
	comfy, gguf          string
	yaml, output, models string
}

func comfyPaths(home string) pcPaths {
	root := filepath.Dir(engineRoot(home)) // %LOCALAPPDATA%\lai
	venv := filepath.Join(root, "comfyui", "venv")
	py := filepath.Join(venv, "Scripts", "python.exe")
	if runtime.GOOS != "windows" {
		py = filepath.Join(venv, "bin", "python")
	}
	comfy := filepath.Join(root, "comfyui", "ComfyUI")
	return pcPaths{
		home: home, root: root,
		uv: filepath.Join(root, "uv", "uv.exe"), pyDir: filepath.Join(root, "python"),
		venv: venv, python: py,
		comfy: comfy, gguf: filepath.Join(comfy, "custom_nodes", "ComfyUI-GGUF"),
		yaml: filepath.Join(root, "comfyui", "extra_model_paths.yaml"), output: filepath.Join(root, "comfyui", "output"),
		models: filepath.Join(home, "models", "image"),
	}
}

// modelPathsYAML points ComfyUI at the registry's models directory (forward slashes: no escaping in YAML).
func (p pcPaths) modelPathsYAML() string {
	return fmt.Sprintf(`lai:
    base_path: %s
    diffusion_models: diffusion_models
    unet: diffusion_models
    text_encoders: text_encoders
    clip: text_encoders
    vae: vae
`, filepath.ToSlash(p.models))
}

// writeModelPaths (re)writes extra_model_paths.yaml; the content is fixed, so this is idempotent.
func (p pcPaths) writeModelPaths() error {
	if b, err := os.ReadFile(p.yaml); err == nil && string(b) == p.modelPathsYAML() {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p.yaml), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p.yaml, []byte(p.modelPathsYAML()), 0o644)
}

// depsInstalled: torch, ComfyUI's own requirements (aiohttp) and the GGUF node's (gguf) are in the venv.
// A by-hand install with the same layout counts.
func (p pcPaths) depsInstalled() bool {
	site := filepath.Join(p.venv, "Lib", "site-packages")
	if runtime.GOOS != "windows" {
		matches, _ := filepath.Glob(filepath.Join(p.venv, "lib", "python*", "site-packages"))
		if len(matches) == 0 {
			return false
		}
		site = matches[0]
	}
	return exists(filepath.Join(site, "torch")) && exists(filepath.Join(site, "aiohttp")) && exists(filepath.Join(site, "gguf"))
}

func (p pcPaths) uvEnv() []string { return append(os.Environ(), "UV_PYTHON_INSTALL_DIR="+p.pyDir) }

// uvCmd builds a uv command; it prints its progress to the terminal.
func (p pcPaths) uvCmd(args ...string) *exec.Cmd {
	c := exec.Command(p.uv, args...)
	c.Env, c.Stdout, c.Stderr = p.uvEnv(), os.Stdout, os.Stderr
	return c
}

// installTopDir unpacks a GitHub archive (one top directory) so its contents end up in dest.
func installTopDir(zipPath, dest string) error {
	tmp := dest + ".unpack"
	os.RemoveAll(tmp)
	if err := unzip(zipPath, tmp); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return fmt.Errorf("%s: expected one top directory, got %d entries", filepath.Base(zipPath), len(entries))
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.Rename(filepath.Join(tmp, entries[0].Name()), dest)
}

// imageSteps are the `lai setup --image` steps: uv, a Python 3.12 venv, ComfyUI, ComfyUI-GGUF, torch and
// requirements, the model paths file. Each is skipped when already there.
func imageSteps(home string) []step {
	p := comfyPaths(home)
	cache := filepath.Join(home, ".cache", "lai")
	fetch := func(url, sha string) (string, error) {
		if err := os.MkdirAll(cache, 0o755); err != nil {
			return "", err
		}
		return fetchVerified(url, sha, cache)
	}
	return []step{
		{"uv " + uvVersion, func() bool { return exists(p.uv) }, func() error {
			z, err := fetch(uvURL, uvSHA)
			if err != nil {
				return err
			}
			return unzip(z, filepath.Dir(p.uv))
		}, "download uv " + uvVersion + " into " + filepath.Dir(p.uv)},
		{"Python " + pyVersion + " venv", func() bool { return exists(p.python) }, func() error {
			return p.uvCmd("venv", "--python", pyVersion, p.venv).Run()
		}, "uv venv --python " + pyVersion + " " + p.venv},
		{"ComfyUI " + comfyTag, func() bool { return exists(filepath.Join(p.comfy, "main.py")) }, func() error {
			z, err := fetch(comfyZipURL, comfyZipSHA)
			if err != nil {
				return err
			}
			return installTopDir(z, p.comfy)
		}, "unpack ComfyUI " + comfyTag + " into " + p.comfy},
		{"ComfyUI-GGUF " + ggufCommit[:7], func() bool { return exists(filepath.Join(p.gguf, "__init__.py")) }, func() error {
			z, err := fetch(ggufURL, ggufSHA)
			if err != nil {
				return err
			}
			return installTopDir(z, p.gguf)
		}, "unpack ComfyUI-GGUF into " + p.gguf},
		{"torch (cu128) and requirements", p.depsInstalled, func() error {
			if err := p.uvCmd("pip", "install", "--python", p.python, "torch", "torchvision", "torchaudio", "--index-url", torchIndex).Run(); err != nil {
				return err
			}
			return p.uvCmd("pip", "install", "--python", p.python,
				"-r", filepath.Join(p.comfy, "requirements.txt"), "-r", filepath.Join(p.gguf, "requirements.txt")).Run()
		}, "uv pip install torch (cu128), then ComfyUI and ComfyUI-GGUF requirements"},
		{"model paths (" + p.yaml + ")", func() bool { return fileHas(p.yaml, p.modelPathsYAML()) }, p.writeModelPaths,
			"point ComfyUI at " + strings.ReplaceAll(p.models, `\`, "/")},
	}
}
