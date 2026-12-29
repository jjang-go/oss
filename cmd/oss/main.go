package main

import (
	"fmt"
	"os"

	"github.com/jjang-go/oss/cmd/oss/cmd"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/memory"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

func main() {
	root := cmd.NewRootCmd(nil)
	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
