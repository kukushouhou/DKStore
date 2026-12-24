//go:build windows

package transport

import "os"

func preserveFileOwner(_ os.FileInfo, _ string) {}
