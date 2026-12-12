package main

import (
	"embed"
	"fmt"
	"os"

	"praxis/wails"
)

// 嵌入前端构建产物，使发布的桌面二进制不依赖运行时静态目录。
//
//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := wails.NewApp(assets)
	if err := app.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "praxis desktop run failed: %v\n", err)
		os.Exit(1)
	}
}
