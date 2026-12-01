package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"feidex/internal/config"
)

var setupFeishu = config.SetupFeishu

func runFeishu(args []string) int {
	if len(args) == 0 {
		printFeishuUsage()
		return 0
	}
	switch args[0] {
	case "setup":
		return runFeishuSetup(config.FeishuSetupAuto, args[1:])
	case "new":
		return runFeishuSetup(config.FeishuSetupNew, args[1:])
	case "bind":
		return runFeishuSetup(config.FeishuSetupBind, args[1:])
	case "help", "--help", "-h":
		printFeishuUsage()
		return 0
	default:
		printFeishuUsage()
		return 1
	}
}

func runFeishuSetup(mode config.FeishuSetupMode, args []string) int {
	fs := flag.NewFlagSet("feishu", flag.ContinueOnError)
	configPath := fs.String("config", "config.toml", "path to config file")
	workspace := fs.String("workspace", "", "workspace id to create when config does not exist")
	appPair := fs.String("app", "", "existing app_id:app_secret")
	appID := fs.String("app-id", "", "existing app id")
	appSecret := fs.String("app-secret", "", "existing app secret")
	domain := fs.String("domain", "", "open platform domain: feishu (default) or lark")
	timeout := fs.Int("timeout", 600, "registration timeout in seconds")
	qrImage := fs.String("qr-image", "", "optional PNG path for saved QR code")
	frontendID := fs.String("frontend-id", "", "add or update a [[frontend]] entry instead of top-level [feishu]")
	backend := fs.String("backend", "", "backend for the new frontend (codex, claude, dsh, or agy)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	resolvedAppSecret := strings.TrimSpace(*appSecret)
	if resolvedAppSecret == "" && strings.TrimSpace(*appPair) == "" && strings.TrimSpace(*appID) != "" && mode != config.FeishuSetupNew {
		resolvedAppSecret = strings.TrimSpace(os.Getenv("FEIDEX_SETUP_APP_SECRET"))
	}
	if err := setupFeishu(mode, config.FeishuSetupOptions{
		ConfigPath: *configPath,
		Workspace:  *workspace,
		AppPair:    *appPair,
		AppID:      *appID,
		AppSecret:  resolvedAppSecret,
		Domain:     *domain,
		Timeout:    time.Duration(*timeout) * time.Second,
		QRImage:    *qrImage,
		FrontendID: *frontendID,
		Backend:    *backend,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "feishu setup failed: %v\n", err)
		return 1
	}
	return 0
}

func printFeishuUsage() {
	fmt.Println(`Usage:
  feidex feishu setup [--config config.toml] [--frontend-id id] [--backend codex|claude|dsh|agy] [--domain feishu|lark]
  feidex feishu new [--config config.toml] [--frontend-id id] [--backend codex|claude|dsh|agy]
  feidex feishu bind --app app_id:app_secret [--config config.toml] [--frontend-id id] [--backend codex|claude|dsh|agy] [--domain feishu|lark]`)
}
