package cmd

import (
	"context"
	"fmt"
	"github.com/xtls/xray-core/proxy/vless"

	"github.com/spf13/cobra"
	"github.com/xtls/xray-core/core"
)

var (
	version  = "0.9.12"
	codename = "XrayR"
	intro    = "A Xray backend that supports many panels"
)

func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print current version of XrayR",
		Run: func(cmd *cobra.Command, args []string) {
			showVersion()
		},
	})
}

func showVersion() {
	fmt.Printf("%s %s (%s) \n", codename, version, intro)
	if _, ok := any((*vless.MemoryAccount)(nil)).(interface{ SessionLifetime() context.Context }); ok {
		fmt.Printf("Xray-core %s (compat)\n", core.Version())
	} else {
		fmt.Printf("Xray-core %s (unpatched, use scripts/go-compat.sh)\n", core.Version())
	}
}
