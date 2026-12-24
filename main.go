// Keep standard TCP as the listener default. Explicit socket settings still win.
//go:debug multipathtcp=0

package main

import (
	log "github.com/sirupsen/logrus"
	"github.com/wyx2685/XrayR/cmd"
)

func main() {
	if err := cmd.Execute(); err != nil {
		log.Fatal(err)
	}
}
