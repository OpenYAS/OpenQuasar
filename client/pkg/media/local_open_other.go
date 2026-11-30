//go:build !linux

package media

import "os"

const localReadFlags = os.O_RDONLY
