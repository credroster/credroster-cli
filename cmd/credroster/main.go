// Command credroster reads your credentials from Credroster with an exchange token and hands them to programs.
//
//	go install credroster.dev/cli/cmd/credroster@latest
package main

import (
	"os"

	"credroster.dev/cli/internal/app"
)

func main() {
	os.Exit(app.Main(os.Args[1:], app.System()))
}
