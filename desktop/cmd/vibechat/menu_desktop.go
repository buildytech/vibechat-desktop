package main

import (
	"os"
	goruntime "runtime"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/buildytech/vibechat-desktop/internal/appid"
)

// menuActions are the app's own menu items' handlers.
type menuActions struct {
	Settings, AddServer, SwitchServer func(*application.Context)
}

// appMenu is the native application menu: Settings… (CmdOrCtrl+,) opens the Settings screen of the server's Studio
// through open (remote.Manager.Open: a fresh sign-in on the server's origin; not connected, the start screen); Add
// server… and Switch server… close the live connection and show the start screen's Add form or server list
// (remote.Manager.ShowServers, ADR 0023: only the app itself manages the saved servers); the rest are the platform's
// standard menus.
func appMenu(window func() *application.WebviewWindow, open func(route string), showServers func(add bool)) *application.Menu {
	front := func() {
		if w := window(); w != nil {
			w.Show()
			w.Focus()
		}
	}
	return buildMenu(goruntime.GOOS, labels(os.Getenv), menuActions{
		Settings:     func(*application.Context) { front(); go open(settingsRoute) },
		AddServer:    func(*application.Context) { front(); go showServers(true) },
		SwitchServer: func(*application.Context) { front(); go showServers(false) },
	})
}

// buildMenu has the Edit role only on macOS. On Windows (and Linux) the role binds Ctrl+V/C/X/Z/A and Backspace as
// menu accelerators: on Windows each Ctrl+V ran the role's own paste (navigator.clipboard + insertText) besides
// WebView2's, so a paste landed twice (the owner's report; the right-click menu pasted once), and Backspace went to
// the Delete item. WebView2 and WebKitGTK handle the editing keys themselves and have a context menu; macOS needs
// the role, or Cmd+V does nothing in a WKWebView.
func buildMenu(goos string, l menuLabels, a menuActions) *application.Menu {
	menu := application.NewMenu()
	if goos == "darwin" {
		appSub := menu.AddSubmenu(appid.Name)
		appSub.AddRole(application.About)
		appSub.AddSeparator()
		appSub.Add(l.Settings).SetAccelerator(settingsAccelerator).OnClick(a.Settings)
		appSub.Add(l.SwitchServer).OnClick(a.SwitchServer)
		appSub.Add(l.AddServer).OnClick(a.AddServer)
		appSub.AddSeparator()
		appSub.AddRole(application.Hide)
		appSub.AddRole(application.HideOthers)
		appSub.AddRole(application.ShowAll)
		appSub.AddSeparator()
		appSub.AddRole(application.Quit)
		menu.AddRole(application.EditMenu)
	} else {
		file := menu.AddSubmenu("File")
		file.Add(l.Settings).SetAccelerator(settingsAccelerator).OnClick(a.Settings)
		file.Add(l.SwitchServer).OnClick(a.SwitchServer)
		file.Add(l.AddServer).OnClick(a.AddServer)
		file.AddSeparator()
		file.AddRole(application.Quit)
	}
	menu.AddRole(application.ViewMenu)
	menu.AddRole(application.WindowMenu)
	return menu
}
