//go:build wails

package main

import (
	"context"
	"embed"
	"io/fs"
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/jjang-go/oss/internal/app"
	"github.com/jjang-go/oss/internal/logging"
	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/sts"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/ibmcos"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/memory"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/oci"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

//go:embed all:assets
var rawAssets embed.FS

func main() {
	zl, err := logging.New(false)
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = zl.Sync() }()

	assets, err := fs.Sub(rawAssets, "assets")
	if err != nil {
		log.Fatal(err)
	}

	migrate.RegisterManagedBatchProvider(sts.NewProvider(sts.Config{}))
	svc := app.NewService(app.ServiceOptions{Logger: zl})
	var desktopApp *App
	desktopApp = NewApp(svc, func(event string, data any) {
		if desktopApp != nil && desktopApp.ctx != nil {
			runtime.EventsEmit(desktopApp.ctx, event, data)
		}
	})

	err = wails.Run(&options.App{
		Title:  "OSS Explorer",
		Width:  1280,
		Height: 800,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup: func(ctx context.Context) {
			desktopApp.startup(ctx)
		},
		Bind: []any{
			desktopApp,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
