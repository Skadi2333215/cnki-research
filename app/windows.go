package main

import (
	"debug/pe"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func windowsFolder(path string, id *windows.KNOWNFOLDERID) string {
	if filepath.IsAbs(path) {
		return path
	}
	folder, _ := windows.KnownFolderPath(id, windows.KF_FLAG_DONT_VERIFY)
	return folder
}

func appCacheDir() string {
	path, _ := os.UserCacheDir()
	path = windowsFolder(path, windows.FOLDERID_LocalAppData)
	if path == "" {
		return ""
	}
	return filepath.Join(path, "CNKIResearch")
}

func registeredEdgePaths() []string {
	const path = `Software\Microsoft\Windows\CurrentVersion\App Paths\msedge.exe`
	var paths []string
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
			k, err := registry.OpenKey(root, path, registry.QUERY_VALUE|view)
			if err != nil {
				continue
			}
			value, kind, err := k.GetStringValue("")
			k.Close()
			if err == nil && kind == registry.EXPAND_SZ {
				value, err = registry.ExpandString(value)
			}
			if err == nil {
				paths = append(paths, strings.Trim(strings.TrimSpace(value), "\""))
			}
		}
	}
	return paths
}

func showError(msg, title *uint16) {
	windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(msg)), uintptr(unsafe.Pointer(title)), 16)
}

func nativeWindowsArch() string {
	var process, native uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &process, &native); err == nil && native == pe.IMAGE_FILE_MACHINE_ARM64 {
		return "arm64"
	}
	return runtime.GOARCH
}

func openInBrowser(target string) error {
	url, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, url, nil, nil, 1)
}

type windowRect struct {
	left, top, right, bottom int32
}

func desktopWindowSize() (uint, uint) {
	user32 := windows.NewLazySystemDLL("user32.dll")
	dpi := uintptr(96)
	if getDPI := user32.NewProc("GetDpiForSystem"); getDPI.Find() == nil {
		if value, _, _ := getDPI.Call(); value != 0 {
			dpi = value
		}
	}
	width, height := uint(1240*dpi/96), uint(860*dpi/96)
	const spiGetWorkArea = 0x0030
	var work windowRect
	if ok, _, _ := user32.NewProc("SystemParametersInfoW").Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0); ok != 0 {
		width = min(width, uint(work.right-work.left)*95/100)
		height = min(height, uint(work.bottom-work.top)*95/100)
	}
	return width, height
}

// The WebView handles resizing its content when the host window changes size.
// Handle the host's DPI changes and tick progress from the Windows message loop.
func watchDesktopWindow(hwnd uintptr, tick func()) error {
	const (
		timerID       = 1
		wmTimer       = 0x0113
		wmDPIChanged  = 0x02E0
		wmNCDestroy   = 0x0082
		keepZAndFocus = 0x0014 // SWP_NOZORDER | SWP_NOACTIVATE
	)
	user32 := windows.NewLazySystemDLL("user32.dll")
	comctl := windows.NewLazySystemDLL("comctl32.dll")
	moveMemory := windows.NewLazySystemDLL("ntdll.dll").NewProc("RtlMoveMemory")
	setPos := user32.NewProc("SetWindowPos")
	stopTimer := user32.NewProc("KillTimer")
	removeSubclass := comctl.NewProc("RemoveWindowSubclass")
	defSubclass := comctl.NewProc("DefSubclassProc")
	proc := windows.NewCallback(func(h, msg, wp, lp, id, ref uintptr) uintptr {
		switch msg {
		case wmTimer:
			if wp == timerID {
				tick()
				return 0
			}
		case wmDPIChanged:
			var r windowRect
			moveMemory.Call(uintptr(unsafe.Pointer(&r)), lp, unsafe.Sizeof(r))
			setPos.Call(h, 0, uintptr(r.left), uintptr(r.top), uintptr(r.right-r.left), uintptr(r.bottom-r.top), keepZAndFocus)
			return 0
		case wmNCDestroy:
			stopTimer.Call(h, timerID)
			removeSubclass.Call(h, ref, id)
		}
		result, _, _ := defSubclass.Call(h, msg, wp, lp)
		return result
	})
	if ok, _, err := comctl.NewProc("SetWindowSubclass").Call(hwnd, proc, timerID, proc); ok == 0 {
		return err
	}
	if ok, _, err := user32.NewProc("SetTimer").Call(hwnd, timerID, 500, 0); ok == 0 {
		removeSubclass.Call(hwnd, proc, timerID)
		return err
	}
	return nil
}

func pickFolder() (string, error) {
	dialog := "$d=New-Object Windows.Forms.FolderBrowserDialog; $property='SelectedPath'"
	cmd := exec.Command("powershell.exe", "-NoProfile", "-STA", "-Command", "Add-Type -AssemblyName System.Windows.Forms; [Console]::OutputEncoding=[Text.UTF8Encoding]::new($false); "+dialog+"; $owner=New-Object Windows.Forms.Form; $owner.TopMost=$true; if ($d.ShowDialog($owner) -eq 'OK') {[Console]::Write($d.$property)}; $owner.Dispose(); $d.Dispose()")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	b, e := cmd.Output()
	return strings.TrimSpace(string(b)), e
}
