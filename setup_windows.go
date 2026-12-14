//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
)

const strataInstaller = "https://github.com/Niko1221/Strata/releases/latest/download/install.ps1"

// platformSteps installs the chosen engine into the user's AppData, no admin rights.
// ComfyUI and the GPU wired limit are Mac-only.
func platformSteps(reg *Registry, home, engine string) ([]step, error) {
	cache := filepath.Join(home, ".cache", "lai")
	root := engineRoot(home)
	eng, err := engineByName(engine)
	if err != nil {
		return nil, err
	}
	var do func() error
	switch engine {
	case "strata":
		do = func() error { return installStrata(cache) }
	case "llamacpp":
		do = func() error { return installLlamacpp(filepath.Join(root, "llamacpp"), cache) }
	case "betelgeuse":
		do = func() error { return installBetelgeuse(filepath.Join(root, "betelgeuse"), cache) }
	}
	return []step{{"engine " + engine, func() bool { return eng.Available() == nil }, do, "install " + engine + " into " + root}}, nil
}

// imageSetupSteps installs ComfyUI for pictures (uv, Python, torch; no admin).
func imageSetupSteps(home string) ([]step, error) { return imageSteps(home), nil }

// autostartStep is the scheduled task that starts lai server at boot. Registering it needs admin, so lai prints
// the one elevated PowerShell command and never elevates itself. With Tailscale installed the server listens on
// the tailnet (and the command opens the firewall for it); without, on this machine only, and a note says how to change that.
func autostartStep(home, listen string) (step, error) {
	if listen == "" {
		if _, err := tailscaleBin(); err == nil {
			listen = "tailscale"
		}
	}
	u, err := user.Current()
	if err != nil {
		return step{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return step{}, err
	}
	cmd := serverAdminCommand(u.Username, exe, listen)
	return step{"lai server at boot (scheduled task)",
		func() bool { return exec.Command("schtasks", "/Query", "/TN", "lai server").Run() == nil },
		func() error {
			fmt.Printf("     needs admin once; paste this into an elevated PowerShell:\n\n%s\n\n", cmd)
			if listen == "" {
				fmt.Println("     No Tailscale found, so the task starts lai server for this machine only (127.0.0.1).")
				fmt.Println("     To serve other machines run lai setup --server --autostart --listen <addr> (e.g. 0.0.0.0:15240 on a trusted LAN; open the firewall yourself).")
			}
			return nil
		}, "print the admin command for the scheduled task"}, nil
}

func installStrata(cache string) error {
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return err
	}
	script, err := httpGetString(strataInstaller)
	if err != nil {
		return err
	}
	p := filepath.Join(cache, "strata-install.ps1")
	if err := os.WriteFile(p, []byte(script), 0o644); err != nil {
		return err
	}
	c := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", p)
	c.Stdout, c.Stderr, c.Stdin = os.Stdout, os.Stderr, os.Stdin
	return c.Run()
}

func installLlamacpp(dir, cache string) error {
	rels, err := recentReleases("ggml-org/llama.cpp")
	if err != nil {
		return err
	}
	var rel ghRelease
	var main ghAsset
	for _, r := range rels {
		if a, err := r.find("llama-"+r.Tag+"-bin-win-cuda-12.4-x64", ".zip"); err == nil {
			rel, main = r, a
			break
		}
	}
	if main.Name == "" {
		return fmt.Errorf("no recent llama.cpp release has a Windows CUDA 12.4 build")
	}
	rt, err := rel.find("cudart-llama-bin-win-cuda-12.4-x64", ".zip")
	if err != nil {
		return err
	}
	var shas []string
	for _, a := range []ghAsset{main, rt} {
		s, err := a.sha256()
		if err != nil {
			return err
		}
		shas = append(shas, s)
	}
	return installZips(dir, cache, []ghAsset{main, rt}, shas)
}

func installBetelgeuse(dir, cache string) error {
	rel, err := latestRelease("Betelgeuse-AI/Betelgeuse")
	if err != nil {
		return err
	}
	zipAsset, err := rel.find("betelgeuse-", "-windows-x86_64-cuda12.zip")
	if err != nil {
		return err
	}
	man, err := rel.find("install-manifest", ".txt")
	if err != nil {
		return err
	}
	text, err := httpGetString(man.URL)
	if err != nil {
		return err
	}
	sha, err := manifestSHA256(text, zipAsset.Name)
	if err != nil {
		return err
	}
	if err := installZips(dir, cache, []ghAsset{zipAsset}, []string{sha}); err != nil {
		return err
	}
	fmt.Println("     hiding the bundled nvcuda.dll (it shadows the system driver)")
	return renameBundledNvcuda(dir)
}
