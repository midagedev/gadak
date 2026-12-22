//go:build darwin || linux

package term

import (
	"os"

	"golang.org/x/sys/unix"
)

// eraseWholeCharacters sets IUTF8, as terminal programs do: erasing in the
// kernel's line editing then takes a whole character. Without it a DEL after
// a Korean syllable takes the last of its three bytes and the program reads the
// other two (GDK-2123). The macOS app needs this for typing too: its web view
// has the input method replace a syllable while it grows, which reaches the
// shell as a DEL and the new one.
func eraseWholeCharacters(tty *os.File) error {
	t, err := unix.IoctlGetTermios(int(tty.Fd()), ioctlGetTermios)
	if err != nil {
		return err
	}
	t.Iflag |= unix.IUTF8
	return unix.IoctlSetTermios(int(tty.Fd()), ioctlSetTermios, t)
}
