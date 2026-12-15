// Command args prints, as a JSON array, the arguments a claude chat helper
// starts with (internal/server.ChatHelperArgs), for spike.py. With
// -brief PAGE VERSION TITLE BY it prints the brief such a helper gets
// instead (internal/server.ChatBriefText), for a live run.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/jhjaggars/comebye/internal/server"
)

func main() {
	if len(os.Args) == 6 && os.Args[1] == "-brief" {
		v, _ := strconv.Atoi(os.Args[3])
		fmt.Print(server.ChatBriefText(os.Args[2], v, os.Args[4], os.Args[5]))
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(server.ChatHelperArgs())
}
