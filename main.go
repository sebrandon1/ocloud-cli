// Command ocloud drives Red Hat O-Cloud Manager (oran-o2ims).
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
