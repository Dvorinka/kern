// Command docgen generates docs/coverage.md, docs/cli.md, docs/mcp.md and
// llms.txt from the API spec and the agentdocs catalog.
package main

import (
	"fmt"
	"os"

	"github.com/dvorinka/kern/internal/agentdocs"
)

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	names, err := agentdocs.WriteAll(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docgen:", err)
		os.Exit(1)
	}
	for _, n := range names {
		fmt.Println("wrote", n)
	}
}
