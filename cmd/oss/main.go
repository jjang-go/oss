package main

import (
	"fmt"
	"os"

	"github.com/jjang-go/oss/cmd/oss/cmd"
	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/sts"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/ibmcos"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/memory"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/oci"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

func main() {
	migrate.RegisterManagedBatchProvider(sts.NewProvider(sts.Config{}))
	root := cmd.NewRootCmd(nil)
	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
