package main

import (
	"context"
	"embed"
	"log"
	"log/slog"
	"runtime"
	"time"

	"github.com/linlay/agent-exec-proxy/desktop/internal/artwork"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed all:frontend/dist
var assets embed.FS

// Set at build time together with the Wails devtools build tag.
var enableDevTools string

func launchEnabled() bool {
	app := application.Get()
	if app == nil || app.Autostart == nil {
		return false
	}
	enabled, _ := app.Autostart.IsEnabled()
	return enabled
}
func (p *Panel) SetAutoLaunch(enable bool) error {
	am := application.Get().Autostart
	if enable {
		return am.Enable()
	}
	return am.Disable()
}
func main() {
	bundled, err := config.LoadEnvironment("")
	if err != nil {
		log.Fatal(err)
	}
	product := bundled.ProductName()
	paths, err := config.DefaultPaths(false)
	if err != nil {
		log.Fatal(err)
	}
	p := newPanel(paths.ConfigFile)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var win *application.WebviewWindow
	show := func() {
		if win != nil {
			win.Show()
			win.Restore()
			win.Focus()
		}
	}
	app := application.New(application.Options{
		Name: product, Description: "工作区远程访问", LogLevel: slog.LevelWarn,
		Assets:         application.AssetOptions{Handler: application.BundledAssetFileServer(assets)},
		Mac:            application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: false},
		Services:       []application.Service{application.NewService(p)},
		SingleInstance: &application.SingleInstanceOptions{UniqueID: bundled.BundleID(), OnSecondInstanceLaunch: func(application.SecondInstanceData) { show() }},
		OnShutdown:     func() { cancel(); p.CancelLogin(); _ = p.Stop() },
	})
	if err := p.initialize(); err != nil {
		slog.Warn("profile unavailable", "error", err)
	}
	win = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: product, Width: 1000, Height: 690, MinWidth: 838, MinHeight: 608, URL: "/",
		Mac: application.MacWindow{TitleBar: application.MacTitleBarHiddenInset},
	})
	p.focus = show
	p.openURL = app.Browser.OpenURL
	p.choose = func(folder bool) (string, error) {
		dlg := app.Dialog.OpenFile().AttachToWindow(win).CanChooseDirectories(folder).CanChooseFiles(!folder).CanCreateDirectories(folder)
		if folder {
			dlg.SetTitle("选择要共享的工作区").SetButtonText("选择工作区")
		} else {
			dlg.SetTitle("导入执行控制器环境包").AddFilter(config.ControllerName, "*.zip;*.json")
		}
		return dlg.PromptForSingleSelection()
	}
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) { win.Hide(); e.Cancel() })
	app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) { show() })
	tray := app.SystemTray.New()
	if runtime.GOOS == "darwin" {
		tray.SetTemplateIcon(artwork.Icon(40, true))
	} else {
		tray.SetIcon(artwork.Icon(64, false))
	}
	menu := app.NewMenu()
	title := menu.Add(product).SetEnabled(false)
	account := menu.Add("未登录").SetEnabled(false)
	menu.AddSeparator()
	menu.Add("打开控制面板").OnClick(func(*application.Context) { show() })
	if enableDevTools == "true" {
		menu.Add("开发者工具").OnClick(func(*application.Context) { show(); win.OpenDevTools() })
	}
	navigate := func(page string) func(*application.Context) {
		return func(*application.Context) { show(); win.EmitEvent("navigate", page) }
	}
	menu.Add("工作区…").OnClick(navigate("workspace"))
	menu.Add("主控设备…").OnClick(navigate("devices"))
	menu.Add("访问权限…").OnClick(navigate("access"))
	menu.AddSeparator()
	action := menu.Add("启动代理").OnClick(func(*application.Context) {
		go func() {
			p.mu.Lock()
			active := p.stop != nil
			p.mu.Unlock()
			if active {
				_ = p.Stop()
			} else if err := p.Start(); err != nil {
				show()
				win.EmitEvent("navigate", "home")
			}
		}()
	})
	menu.Add("设置…").OnClick(navigate("settings"))
	menu.AddSeparator()
	menu.Add("退出" + config.ControllerName).OnClick(func(*application.Context) { app.Quit() })
	tray.SetMenu(menu)
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		var old [3]string
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.mu.Lock()
				live, active := p.running, p.stop != nil
				p.mu.Unlock()
				label, button, user := "已暂停", "启动代理", "未登录"
				if active {
					label, button = "正在连接", "暂停代理"
				}
				cfg, err := config.LoadForManagement(p.path)
				if err == nil {
					auth := snapshot(cfg)
					if live != nil {
						auth = live.Identity.Snapshot()
						if live.Client.Status().Connected {
							label = "已连接"
						}
					}
					if auth.Subject != "" {
						user = auth.Name
						if user == "" {
							user = auth.Email
						}
						if user == "" {
							user = "已登录"
						}
					}
					if cfg.Brand != "" && cfg.Brand != bundled.Brand {
						user = cfg.Brand + "  ·  " + user
					}
				}
				next := [3]string{label, button, user}
				if old != next {
					title.SetLabel(product + "  ·  " + label)
					action.SetLabel(button)
					account.SetLabel(user)
					tray.SetTooltip(product + " · " + label)
					old = next
				}
			}
		}
	}()
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
