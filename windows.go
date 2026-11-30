package main

import (
	"golang.org/x/sys/windows"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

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
