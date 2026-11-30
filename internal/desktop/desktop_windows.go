//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procRegisterWindowMsg   = user32.NewProc("RegisterWindowMessageW")
	procCreateIconFromResEx = user32.NewProc("CreateIconFromResourceEx")
	procMessageBoxW         = user32.NewProc("MessageBoxW")
	shell32                 = syscall.NewLazyDLL("shell32.dll")
	procShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	procAttachConsole       = kernel32.NewProc("AttachConsole")
	advapi32                = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW       = advapi32.NewProc("RegOpenKeyExW")
	procRegSetValueExW      = advapi32.NewProc("RegSetValueExW")
	procRegQueryValueExW    = advapi32.NewProc("RegQueryValueExW")
	procRegDeleteValueW     = advapi32.NewProc("RegDeleteValueW")
	procRegCloseKey         = advapi32.NewProc("RegCloseKey")
)

const (
	wmApp          = 0x8000
	wmTray         = wmApp + 1
	wmUpdate       = wmApp + 2
	wmQuit         = wmApp + 3
	wmLButtonDbl   = 0x0203
	wmLButtonUp    = 0x0202
	wmRButtonUp    = 0x0205
	wmContextMenu  = 0x007B
	nimAdd         = 0
	nimModify      = 1
	nimDelete      = 2
	nifMessage     = 0x1
	nifIcon        = 0x2
	nifTip         = 0x4
	mfString       = 0x0
	mfGrayed       = 0x1
	mfSeparator    = 0x800
	tpmReturnCmd   = 0x100
	tpmRightButton = 0x2
	tpmBottomAlign = 0x20

	cmdOpen       = 1
	cmdConnect    = 2
	cmdDisconnect = 3
	cmdExit       = 4
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type notifyIconData struct {
	Size            uint32
	Wnd             uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            uintptr
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GUIDItem        [16]byte
	BalloonIcon     uintptr
}

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

// Tray is the notification area icon.
type Tray struct {
	cb         Callbacks
	hwnd       uintptr
	icon       uintptr
	taskbarMsg uintptr
	mu         sync.Mutex
	tip        string
	ready      chan struct{}
	done       chan struct{}
}

var current *Tray

// StartTray shows the icon; it runs its own message loop on a locked thread.
func StartTray(cb Callbacks) (*Tray, error) {
	t := &Tray{cb: cb, ready: make(chan struct{}), done: make(chan struct{})}
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer close(t.done)
		if err := t.create(); err != nil {
			errc <- err
			return
		}
		errc <- nil
		t.loop()
	}()
	if err := <-errc; err != nil {
		return nil, err
	}
	go t.refresh()
	return t, nil
}

func (t *Tray) create() error {
	current = t
	inst, _, _ := procGetModuleHandleW.Call(0)
	cls, _ := syscall.UTF16PtrFromString("RadioFoundryScannerTray")
	wc := wndClassEx{WndProc: syscall.NewCallback(wndProc), Instance: inst, ClassName: cls}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if r, _, e := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("RegisterClassEx: %v", e)
	}
	title, _ := syscall.UTF16PtrFromString("RadioFoundry Scanner")
	h, _, e := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)), 0,
		0, 0, 0, 0, 0, 0, inst, 0)
	if h == 0 {
		return fmt.Errorf("CreateWindowEx: %v", e)
	}
	t.hwnd = h
	tb, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	t.taskbarMsg, _, _ = procRegisterWindowMsg.Call(uintptr(unsafe.Pointer(tb)))
	p := iconPNG(32)
	t.icon, _, _ = procCreateIconFromResEx.Call(uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)), 1, 0x00030000, 32, 32, 0)
	runtime.KeepAlive(p)
	return t.notify(nimAdd)
}

func (t *Tray) notify(op uintptr) error {
	var d notifyIconData
	d.Size = uint32(unsafe.Sizeof(d))
	d.Wnd = t.hwnd
	d.ID = 1
	d.Flags = nifMessage | nifIcon | nifTip
	d.CallbackMessage = wmTray
	d.Icon = t.icon
	t.mu.Lock()
	tip := t.tip
	t.mu.Unlock()
	if tip == "" {
		tip = "RadioFoundry Scanner"
	}
	u, _ := syscall.UTF16FromString(tip)
	if len(u) > len(d.Tip) {
		u = append(u[:len(d.Tip)-1], 0)
	}
	copy(d.Tip[:], u)
	if r, _, e := procShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(&d))); r == 0 && op != nimDelete {
		return fmt.Errorf("Shell_NotifyIcon: %v", e)
	}
	return nil
}

func (t *Tray) loop() {
	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if r == 0 || int32(r) == -1 {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func wndProc(hwnd, m, wp, lp uintptr) uintptr {
	t := current
	switch {
	case t == nil:
	case m == wmTray:
		switch lp & 0xFFFF {
		case wmLButtonDbl, wmLButtonUp:
			if t.cb.Open != nil {
				go t.cb.Open()
			}
		case wmRButtonUp, wmContextMenu:
			t.menu()
		}
		return 0
	case m == wmUpdate:
		_ = t.notify(nimModify)
		return 0
	case m == wmQuit:
		_ = t.notify(nimDelete)
		procDestroyWindow.Call(hwnd)
		procPostQuitMessage.Call(0)
		return 0
	case t.taskbarMsg != 0 && m == t.taskbarMsg: // Explorer restarted: put the icon back
		_ = t.notify(nimAdd)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, m, wp, lp)
	return r
}

func (t *Tray) menu() {
	st := MenuState{Tooltip: "RadioFoundry Scanner"}
	if t.cb.State != nil {
		st = t.cb.State()
	}
	h, _, _ := procCreatePopupMenu.Call()
	defer procDestroyMenu.Call(h)
	add := func(flags, id uintptr, text string) {
		p, _ := syscall.UTF16PtrFromString(text)
		procAppendMenuW.Call(h, flags, id, uintptr(unsafe.Pointer(p)))
	}
	add(mfString|mfGrayed, 0, st.Tooltip)
	add(mfSeparator, 0, "")
	add(mfString, cmdOpen, "Open dashboard")
	if st.Connected {
		add(mfString, cmdDisconnect, "Disconnect from the radio")
	} else {
		add(mfString, cmdConnect, "Connect to the radio")
	}
	add(mfSeparator, 0, "")
	add(mfString, cmdExit, "Exit")
	var pt struct{ X, Y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(h, tpmReturnCmd|tpmRightButton|tpmBottomAlign, uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	var f func()
	switch cmd {
	case cmdOpen:
		f = t.cb.Open
	case cmdConnect:
		f = t.cb.Connect
	case cmdDisconnect:
		f = t.cb.Disconnect
	case cmdExit:
		f = t.cb.Exit
	}
	if f != nil {
		go f()
	}
}

// refresh keeps the tooltip current.
func (t *Tray) refresh() {
	tk := time.NewTicker(2 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-t.done:
			return
		case <-tk.C:
		}
		if t.cb.State == nil {
			continue
		}
		tip := t.cb.State().Tooltip
		t.mu.Lock()
		changed := tip != t.tip
		t.tip = tip
		t.mu.Unlock()
		if changed {
			procPostMessageW.Call(t.hwnd, wmUpdate, 0, 0)
		}
	}
}

// Close removes the icon.
func (t *Tray) Close() {
	procPostMessageW.Call(t.hwnd, wmQuit, 0, 0)
	select {
	case <-t.done:
	case <-time.After(2 * time.Second):
	}
}

// Alert shows an error box (the program has no console).
func Alert(title, text string) {
	tp, _ := syscall.UTF16PtrFromString(title)
	xp, _ := syscall.UTF16PtrFromString(text)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(xp)), uintptr(unsafe.Pointer(tp)), 0x10) // MB_ICONERROR
}

// AttachConsole sends output to the console of the command prompt the program was started from, if any.
func AttachConsole() bool {
	r, _, _ := procAttachConsole.Call(uintptr(^uint32(0))) // ATTACH_PARENT_PROCESS
	if r == 0 {
		return false
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
	return true
}

// --- start at logon: HKCU\Software\Microsoft\Windows\CurrentVersion\Run ---

const (
	hkcu        = 0x80000001
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValue    = "RadioFoundryScanner"
	keyQuery    = 0x0001
	keySetValue = 0x0002
	regSZ       = 1
	errNotFound = 2
)

func openRun(access uint32) (uintptr, error) {
	p, _ := syscall.UTF16PtrFromString(runKey)
	var k uintptr
	if r, _, _ := procRegOpenKeyExW.Call(hkcu, uintptr(unsafe.Pointer(p)), 0, uintptr(access), uintptr(unsafe.Pointer(&k))); r != 0 {
		return 0, fmt.Errorf("opening the Run key: error %d", r)
	}
	return k, nil
}

// StartupCommand is what runs at logon.
func StartupCommand() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`"%s" -no-browser`, exe), nil
}

// AutostartEnabled reports whether the program starts at logon, and with which command.
func AutostartEnabled() (bool, string) {
	k, err := openRun(keyQuery)
	if err != nil {
		return false, ""
	}
	defer procRegCloseKey.Call(k)
	name, _ := syscall.UTF16PtrFromString(runValue)
	buf := make([]uint16, 1024)
	size := uint32(len(buf) * 2)
	var typ uint32
	if r, _, _ := procRegQueryValueExW.Call(k, uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size))); r != 0 {
		return false, ""
	}
	return true, syscall.UTF16ToString(buf)
}

// SetAutostart adds or removes the logon entry for this exe.
func SetAutostart(on bool) error {
	k, err := openRun(keySetValue)
	if err != nil {
		return err
	}
	defer procRegCloseKey.Call(k)
	name, _ := syscall.UTF16PtrFromString(runValue)
	if !on {
		r, _, _ := procRegDeleteValueW.Call(k, uintptr(unsafe.Pointer(name)))
		if r != 0 && r != errNotFound {
			return fmt.Errorf("removing the Run entry: error %d", r)
		}
		return nil
	}
	cmd, err := StartupCommand()
	if err != nil {
		return err
	}
	data, _ := syscall.UTF16FromString(cmd)
	if r, _, _ := procRegSetValueExW.Call(k, uintptr(unsafe.Pointer(name)), 0, regSZ,
		uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)*2)); r != 0 {
		return errors.New("writing the Run entry failed")
	}
	return nil
}

// Supported reports the desktop features exist here.
const Supported = true
