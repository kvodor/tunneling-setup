//go:build !windows

package modes

import "os/exec"

// defaultPing uses the POSIX ping flags: one echo request, two seconds timeout.
func defaultPing(gateway string) (reachable, available bool) {
	path, err := exec.LookPath("ping")
	if err != nil {
		return false, false
	}
	return exec.Command(path, "-c1", "-W2", gateway).Run() == nil, true
}
