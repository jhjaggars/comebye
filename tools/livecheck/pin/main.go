// Command pin prints the claude version comebye pins and its linux-x64
// SHA-256 (internal/driver/claude), for tools/livecheck/realherdr.sh.
package main

import (
	"fmt"

	"github.com/jhjaggars/comebye/internal/driver/claude"
)

func main() { fmt.Println(claude.Version, claude.Checksums[claude.Platform()]) }
