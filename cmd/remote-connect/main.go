package main

import (
	"os"

	"github.com/peter-olom/asiri-remote-connect/internal/remoteconnect"
)

func main() {
	os.Exit(remoteconnect.Main(os.Args[1:]))
}
