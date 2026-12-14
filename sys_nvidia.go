package main

import "os/exec"

// nvidia-smi lookups, for servers with an NVIDIA card (Windows, Linux).

func freeVRAMMB() (int, error) {
	out, err := exec.Command("nvidia-smi", "--query-gpu=memory.free", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0, err
	}
	return parseNvidiaSmi(string(out))
}

func usedVRAMMB() (int, error) {
	out, err := exec.Command("nvidia-smi", "--query-gpu=memory.used", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0, err
	}
	return parseNvidiaSmi(string(out))
}
