// Command ocloud drives Red Hat O-Cloud Manager (oran-o2ims).
//
// It is the same program as the module root; installing from this path gives
// the binary the name the documentation uses.
package main

import (
	"os"

	"github.com/sebrandon1/ocloud-cli/cmd"
)

var version = "dev"

func main() {
	if err := cmd.Execute(version); err != nil {
		os.Exit(cmd.ExitCode(err))
	}
}
