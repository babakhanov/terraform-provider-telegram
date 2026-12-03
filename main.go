// terraform-provider-telegram manages Telegram supergroups, forum topics,
// members, administrators, invite links and pinned messages.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/babakhanov/terraform-provider-telegram/internal/provider"
)

// version is set by the release build.
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run the provider with support for debuggers like delve")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/babakhanov/telegram",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
