// Command icloud-mcp is an MCP server that gives Claude access to iCloud data on a Mac.
package main

import (
	"fmt"
	"os"

	// Blank imports keep the pinned dependencies in go.mod until the packages that use them land.
	_ "github.com/golang-jwt/jwt/v5"
	_ "github.com/ledongthuc/pdf"
	_ "github.com/modelcontextprotocol/go-sdk/mcp"
	_ "golang.org/x/image/draw"
	_ "golang.org/x/net/html"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: icloud-mcp version")
	os.Exit(2)
}
