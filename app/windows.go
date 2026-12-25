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

// Ask Windows which executable handles HTTPS, including custom install paths.
func defaultBrowserPath() string {
	query := windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocQueryStringW")
	const isProtocol = 0x1000
	const executable = 2
	protocol, _ := windows.UTF16PtrFromString("https")
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	hr, _, _ := query.Call(isProtocol, executable, uintptr(unsafe.Pointer(protocol)), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if hr != 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

func registeredBrowserPaths(exe string) []string {
	path := `Software\Microsoft\Windows\CurrentVersion\App Paths\` + exe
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

// Remove the caption while retaining the window's native resize frame.
func useClientTitleBar(hwnd uintptr) bool {
	const (
		styleIndex   = ^uintptr(15) // GWL_STYLE (-16)
		caption      = 0x00C00000   // WS_CAPTION
		refreshFrame = 0x0037       // SWP_FRAMECHANGED | NOMOVE | NOSIZE | NOZORDER | NOACTIVATE
	)
	user32 := windows.NewLazySystemDLL("user32.dll")
	setStyle := user32.NewProc("SetWindowLongW")
	setPosition := user32.NewProc("SetWindowPos")
	style, _, _ := user32.NewProc("GetWindowLongW").Call(hwnd, styleIndex)
	if previous, _, _ := setStyle.Call(hwnd, styleIndex, style&^caption); previous == 0 {
		return false
	}
	if ok, _, _ := setPosition.Call(hwnd, 0, 0, 0, 0, 0, refreshFrame); ok != 0 {
		return true
	}
	setStyle.Call(hwnd, styleIndex, style)
	setPosition.Call(hwnd, 0, 0, 0, 0, 0, refreshFrame)
	return false
}

func desktopWindowCommand(hwnd uintptr, action string) (bool, error) {
	const (
		wmClose         = 0x0010
		wmNCLButtonDown = 0x00A1
		wmSysCommand    = 0x0112
		htCaption       = 2
		scMinimize      = 0xF020
		scMaximize      = 0xF030
		scRestore       = 0xF120
	)
	user32 := windows.NewLazySystemDLL("user32.dll")
	zoomed, _, _ := user32.NewProc("IsZoomed").Call(hwnd)
	var msg, wp, lp uintptr
	switch action {
	case "state":
		return zoomed != 0, nil
	case "minimize":
		msg, wp = wmSysCommand, scMinimize
	case "maximize":
		msg, wp = wmSysCommand, scMaximize
		if zoomed != 0 {
			wp = scRestore
		}
	case "close":
		msg = wmClose
	case "drag":
		button, _, _ := user32.NewProc("GetAsyncKeyState").Call(1) // VK_LBUTTON
		if button&0x8000 == 0 {
			return zoomed != 0, nil
		}
		var point struct{ x, y int32 }
		if ok, _, err := user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&point))); ok == 0 {
			return false, err
		}
		user32.NewProc("ReleaseCapture").Call()
		msg, wp = wmNCLButtonDown, htCaption
		lp = uintptr(uint32(uint16(point.x)) | uint32(uint16(point.y))<<16)
	default:
		return false, syscall.EINVAL
	}
	if ok, _, err := user32.NewProc("PostMessageW").Call(hwnd, msg, wp, lp); ok == 0 {
		return false, err
	}
	return zoomed != 0, nil
}

// The WebView handles resizing its content when the host window changes size.
// Handle DPI changes and report window state and progress from the message loop.
func watchDesktopWindow(hwnd uintptr, tick func(), resize func(maximized bool)) error {
	const (
		timerID       = 1
		wmSize        = 0x0005
		sizeMaximized = 2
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
		case wmSize:
			result, _, _ := defSubclass.Call(h, msg, wp, lp)
			if resize != nil {
				resize(wp == sizeMaximized)
			}
			return result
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
