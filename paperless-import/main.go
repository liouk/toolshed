package main

import (
	"flag"
	"fmt"
	"log"
	"os"
)

func main() {
	configPath := flag.String("config", "~/.config/toolshed/paperless-import/config.yaml", "path to YAML configuration")
	dryRun := flag.Bool("dry-run", false, "download and report what would be uploaded; do not upload or change labels/tags")
	limit := flag.Int("limit", 0, "maximum documents to import in this run; also limits downloads (0 means unlimited)")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: paperless-import [options]")
		flag.PrintDefaults()
	}
	if len(os.Args) == 2 && os.Args[1] == "help" {
		flag.Usage()
		return
	}
	flag.Parse()
	if *limit < 0 {
		fmt.Fprintln(os.Stderr, "paperless-import: -limit must be zero or greater")
		os.Exit(2)
	}

	if err := run(*configPath, *dryRun, *limit); err != nil {
		log.Printf("paperless-import: %v", err)
		os.Exit(1)
	}
}
