//go:build darwin || freebsd || openbsd || netbsd

package frontend

import (
	"os"
	"os/signal"
	"syscall"
	"time"
	"unsafe"
)

const tiocgwinsz = syscall.TIOCGWINSZ

type winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

func queryTerminalSize() (cols, rows int, ok bool) {
	var ws winsize
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		uintptr(syscall.Stdout),
		uintptr(tiocgwinsz),
		uintptr(unsafe.Pointer(&ws)),
	)
	if errno != 0 || ws.Col == 0 || ws.Row == 0 {
		return 0, 0, false
	}
	return int(ws.Col), int(ws.Row), true
}

func watchResize(onResize func()) func() {
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		lastC, lastR, _ := queryTerminalSize()
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ch:
				if c, r, ok := queryTerminalSize(); ok {
					lastC, lastR = c, r
				}
				if onResize != nil {
					onResize()
				}
			case <-ticker.C:
				if c, r, ok := queryTerminalSize(); ok && (c != lastC || r != lastR) {
					lastC, lastR = c, r
					if onResize != nil {
						onResize()
					}
				}
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		select {
		case <-done:
		default:
			close(done)
		}
	}
}
