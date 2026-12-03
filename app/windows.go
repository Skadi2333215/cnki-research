package main

import (
	"os"
	"os/exec"
	"path/filepath"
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
func pickFolder() (string, error) {
	dialog := "$d=New-Object Windows.Forms.FolderBrowserDialog; $property='SelectedPath'"
	cmd := exec.Command("powershell.exe", "-NoProfile", "-STA", "-Command", "Add-Type -AssemblyName System.Windows.Forms; [Console]::OutputEncoding=[Text.UTF8Encoding]::new($false); "+dialog+"; $owner=New-Object Windows.Forms.Form; $owner.TopMost=$true; if ($d.ShowDialog($owner) -eq 'OK') {[Console]::Write($d.$property)}; $owner.Dispose(); $d.Dispose()")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	b, e := cmd.Output()
	return strings.TrimSpace(string(b)), e
}
