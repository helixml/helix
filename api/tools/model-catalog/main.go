package main

import (
	"context"
	"fmt"
	"os"

	"github.com/helixml/helix/api/pkg/model"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "Usage: model-catalog <snapshot-path>")
		os.Exit(2)
	}
	if err := model.DownloadModelCatalog(context.Background(), os.Args[1]); err != nil {
		fmt.Fprintf(os.Stderr, "Download models.dev snapshot: %v\n", err)
		os.Exit(1)
	}
}
