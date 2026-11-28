//go:build windows

package modes

import "os/exec"

// defaultPing uses the Windows ping flags: -n count, -w timeout in milliseconds.
func defaultPing(gateway string) (reachable, available bool) {
	path, err := exec.LookPath("ping.exe")
	if err != nil {
		if path, err = exec.LookPath("ping"); err != nil {
			return false, false
		}
	}
	return exec.Command(path, "-n", "1", "-w", "2000", gateway).Run() == nil, true
}
