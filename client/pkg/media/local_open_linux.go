package media

import (
	"os"
	"syscall"
)

// A FIFO substituted after path validation must not block before f.Stat.
const localReadFlags = os.O_RDONLY | syscall.O_NONBLOCK
