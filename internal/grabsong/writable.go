package grabsong

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// checkWritable fails with a readable message when dir cannot be written by this process.
func checkWritable(dir, name string) error {
	err := syscall.Access(dir, 2 /* W_OK */)
	if err == nil {
		return nil
	}
	code := err.Error()
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.EACCES:
			code = "EACCES"
		case syscall.ENOENT:
			code = "ENOENT"
		case syscall.EROFS:
			code = "EROFS"
		case syscall.ENOTDIR:
			code = "ENOTDIR"
		}
	}
	return fmt.Errorf("grabsong: %s %s is not writable by uid %d (%s)", name, dir, os.Getuid(), code)
}
