//go:build unix

package transfer

import "syscall"

// oNoFollow makes the open fail when the last path element is a symlink.
const oNoFollow = syscall.O_NOFOLLOW
