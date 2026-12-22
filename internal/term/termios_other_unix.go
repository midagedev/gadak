//go:build !windows && !darwin && !linux

package term

import "os"

func eraseWholeCharacters(*os.File) error { return nil }
