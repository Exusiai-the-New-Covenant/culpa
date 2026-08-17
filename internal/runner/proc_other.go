//go:build !unix

package runner

import "os/exec"

// Process groups are a unix concept. On other platforms we fall back to
// killing only the direct child, which is what exec.CommandContext does by
// default. Test helpers spawned by the suite may survive a timeout.
func setProcessGroup(cmd *exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
