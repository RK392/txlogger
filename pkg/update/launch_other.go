//go:build !windows

package update

import "fmt"

func launchInstaller(int, string, string) error {
	return fmt.Errorf("Windows installer launch is only supported on Windows")
}

func scheduleRelaunch(int, string) error {
	return fmt.Errorf("Windows relaunch is only supported on Windows")
}
