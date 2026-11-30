//go:build !windows

package desktop

import "errors"

// Supported reports the desktop features exist here (Windows only).
const Supported = false

// Tray is a no-op off Windows.
type Tray struct{}

func StartTray(cb Callbacks) (*Tray, error) { return nil, errors.New("the tray icon is Windows only") }
func (t *Tray) Close()                      {}
func Alert(title, text string)              {}
func AttachConsole() bool                   { return true }
func AutostartEnabled() (bool, string)      { return false, "" }
func SetAutostart(on bool) error            { return errors.New("starting at logon is set up on Windows only") }
func StartupCommand() (string, error)       { return "", errors.New("Windows only") }

const TaskName = "RadioFoundry Scanner"

func Elevated() bool          { return false }
func BootTaskInstalled() bool { return false }
func SetBootTask(on bool, configPath string) error {
	return errors.New("start at boot is set up on Windows only")
}
func KeepAwake() {}
