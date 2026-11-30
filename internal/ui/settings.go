package ui

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gio"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/gobject"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"codeberg.org/puregotk/puregotk/v4/pango"
	"deedles.dev/trayscale/internal/gutil"
	"deedles.dev/trayscale/internal/locale"
	"deedles.dev/trayscale/internal/metadata"
	"deedles.dev/trayscale/internal/sftpmount"
	"deedles.dev/trayscale/internal/tsutil"
	"tailscale.com/ipn"
	"tailscale.com/tailcfg"
)

var terminalColorSchemes = []string{
	"system",
	"adwaita-dark",
	"adwaita-light",
	"solarized-dark",
	"nord",
}

var monospaceFilterFunc gtk.CustomFilterFunc = func(item, _ uintptr) bool {
	obj := gobject.ObjectNewFromInternalPtr(item)
	if fam, ok := gutil.Cast[pango.FontFamily](obj, pango.FontFamilyGLibType()); ok {
		return fam.IsMonospace()
	}
	if face, ok := gutil.Cast[pango.FontFace](obj, pango.FontFaceGLibType()); ok {
		fam := face.GetFamily()
		if fam == nil {
			return true
		}
		defer fam.Unref()
		return fam.IsMonospace()
	}
	return true
}

func (a *App) initSettings(ctx context.Context) {
	// The default source can be NULL when no schemas are installed.
	source := gio.SettingsSchemaSourceGetDefault()
	if source == nil {
		a.runSettings(ctx)
		return
	}
	schema := source.Lookup(metadata.AppID, true)
	if schema == nil {
		a.runSettings(ctx)
		return
	}
	schema.Unref()

	// Lives as long as the app.
	a.settings = gio.NewSettings(metadata.AppID)
	gutil.Connect(a.settings, a.settings.ConnectChanged, func(_ gio.Settings, key string) {
		switch key {
		case "tray-icon":
			gutil.IdleAdd(func() {
				if a.settings.GetBoolean("tray-icon") {
					a.initTray(ctx)
					return
				}
				a.tray.Close()
				a.tray = nil
			})

		case "taildrop-auto-save", "taildrop-auto-save-dir":
			gutil.IdleAdd(func() {
				// New enable/dir selection should retry files that failed
				// against the previous configuration.
				a.clearAutoSaveFailures()
				a.maybeAutoSaveFiles()
			})

		case "show-offline-peers":
			gutil.IdleAdd(func() {
				if a.win != nil {
					a.win.SetShowOffline(a.settings.GetBoolean("show-offline-peers"))
				}
			})

		case "terminal-font":
			gutil.IdleAdd(func() {
				if a.termWin != nil {
					a.termWin.UpdateFont(a.terminalFont())
				}
			})

		case "terminal-color-scheme":
			gutil.IdleAdd(func() {
				if a.termWin != nil {
					a.termWin.UpdateColorScheme(a.terminalColorScheme())
				}
			})
		}
	})

	a.runSettings(ctx)
}

func (a *App) runSettings(ctx context.Context) {
	if (a.settings == nil) || a.settings.GetBoolean("tray-icon") {
		gutil.IdleAdd(func() {
			a.initTray(ctx)
		})
	}
}

func (a *App) showChangeControlServer(ctx context.Context) {
	go func() {
		getCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		status, err := a.getIPN(getCtx)
		cancel()
		if err != nil {
			slog.Error("get control plane server URL", "err", err)
			gutil.IdleAdd(func() {
				if a.win != nil {
					a.win.Toast(locale.Get("Error setting control URL: %v", err))
				}
			})
			return
		}
		gutil.IdleAdd(func() { a.promptControlServer(ctx, status.Prefs.ControlURL()) })
	}()
}

func (a *App) promptControlServer(ctx context.Context, current string) {
	Prompt{
		Heading: locale.Get("Control Server URL"),
		Purpose: gtk.InputPurposeUrlValue,
		Responses: []PromptResponse{
			{ID: "cancel", Label: locale.Get("_Cancel")},
			{ID: "default", Label: locale.Get("Use _Default")},
			{ID: "set", Label: locale.Get("_Set URL"), Appearance: adw.ResponseSuggestedValue, Default: true},
		},
	}.Show(a, current, func(response, val string) {
		switch response {
		case "default":
			val = ipn.DefaultControlURL
		case "set":
		default:
			return
		}

		go func() {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()

			err := tsutil.SetControlURL(ctx, val)
			if err != nil {
				slog.Error("update control plane server URL", "err", err, "url", val)
				gutil.IdleAdd(func() {
					if a.win != nil {
						a.win.Toast(locale.Get("Error setting control URL: %v", err))
					}
				})
			}
		}()
	})
}

func (a *App) showPreferences() {
	if a.settings == nil {
		a.win.Toast(locale.Get("Settings schema not found"))
		return
	}

	dialog := NewPreferencesDialog()
	a.settings.Bind("tray-icon", &dialog.UseTrayIconRow.Object, "active", gio.GSettingsBindDefaultValue)
	a.settings.Bind("taildrop-auto-save", &dialog.TaildropAutoSaveRow.Object, "active", gio.GSettingsBindDefaultValue)

	// The row's items are in ExitNodeSelection order.
	dialog.ExitNodeSelectionRow.SetSelected(uint32(a.exitNodeSelection()))
	gutil.ConnectNotify(dialog.ExitNodeSelectionRow, "selected", func() {
		sel := tsutil.ExitNodeSelection(dialog.ExitNodeSelectionRow.GetSelected())
		a.settings.SetString("exit-node-selection", sel.String())
	})

	updateAutoSaveSubtitle := func() {
		dir := gutil.SettingsString(a.settings, "taildrop-auto-save-dir")
		if dir == "" {
			dialog.TaildropAutoSaveRow.SetSubtitle(locale.Get("No folder selected"))
			return
		}
		dialog.TaildropAutoSaveRow.SetSubtitle(dir)
	}
	updateAutoSaveSubtitle()

	// Location can only be changed while auto-save is enabled; the
	// switch is the single enable control for the combined row.
	syncFolderButton := func() {
		dialog.TaildropAutoSaveFolderButton.SetSensitive(dialog.TaildropAutoSaveRow.GetActive())
	}
	syncFolderButton()
	gutil.ConnectNotify(dialog.TaildropAutoSaveRow, "active", syncFolderButton)

	selectFolder := func(onCancel func()) {
		fileDialog := gtk.NewFileDialog()
		defer fileDialog.Unref() // The operation keeps it alive.
		fileDialog.SetModal(true)
		fileDialog.SetTitle(locale.Get("Select Auto-save Folder"))
		if dir := gutil.SettingsString(a.settings, "taildrop-auto-save-dir"); dir != "" {
			initial := gio.FileNewForPath(dir)
			fileDialog.SetInitialFolder(initial)
			gutil.Obj(initial).Unref()
		}
		fileDialog.SelectFolder(a.window(), nil, &gutil.AsyncCallback, gutil.Async(func(res *gio.AsyncResultBase) {
			folder, err := fileDialog.SelectFolderFinish(res)
			if err = gutil.Err(err); err != nil || folder == nil {
				if !gutil.ErrHasCode(err, int(gtk.DialogErrorDismissedValue)) {
					slog.Error("select auto-save folder", "err", err)
				}
				if onCancel != nil {
					onCancel()
				}
				return
			}
			a.settings.SetString("taildrop-auto-save-dir", gutil.FilePath(folder))
			gutil.Obj(folder).Unref()
			updateAutoSaveSubtitle()
		}))
	}

	gutil.Connect(dialog.TaildropAutoSaveFolderButton, dialog.TaildropAutoSaveFolderButton.ConnectClicked, func(gtk.Button) {
		selectFolder(nil)
	})

	// Enabling without a directory prompts for a folder; cancel leaves
	// auto-save off so the combined row never ends half-configured.
	gutil.ConnectNotify(dialog.TaildropAutoSaveRow, "active", func() {
		if !dialog.TaildropAutoSaveRow.GetActive() {
			return
		}
		if gutil.SettingsString(a.settings, "taildrop-auto-save-dir") != "" {
			return
		}
		selectFolder(func() {
			a.settings.SetBoolean("taildrop-auto-save", false)
		})
	})

	updateTerminalFontSubtitle := func() {
		dialog.TerminalFontRow.SetSubtitle(a.terminalFont())
	}
	updateTerminalFontSubtitle()

	gutil.Connect(dialog.TerminalFontButton, dialog.TerminalFontButton.ConnectClicked, func(gtk.Button) {
		fontDialog := gtk.NewFontDialog()
		defer fontDialog.Unref()
		fontDialog.SetModal(true)
		fontDialog.SetTitle(locale.Get("Select Terminal Font"))

		filter := gtk.NewCustomFilter(&monospaceFilterFunc, 0, nil)
		fontDialog.SetFilter(&filter.Filter)
		filter.Unref()

		initial := pango.FontDescriptionFromString(a.terminalFont())
		if initial != nil {
			defer initial.Free()
		}
		fontDialog.ChooseFont(a.window(), initial, nil, &gutil.AsyncCallback, gutil.Async(func(res *gio.AsyncResultBase) {
			desc, err := fontDialog.ChooseFontFinish(res)
			if err = gutil.Err(err); err != nil || desc == nil {
				if !gutil.ErrHasCode(err, int(gtk.DialogErrorDismissedValue)) {
					slog.Error("select terminal font", "err", err)
				}
				return
			}
			a.settings.SetString("terminal-font", desc.ToString())
			desc.Free()
			updateTerminalFontSubtitle()
		}))
	})

	schemeIdx := max(0, slices.Index(terminalColorSchemes, a.terminalColorScheme()))
	dialog.TerminalColorSchemeRow.SetSelected(uint32(schemeIdx))
	gutil.ConnectNotify(dialog.TerminalColorSchemeRow, "selected", func() {
		index := int(dialog.TerminalColorSchemeRow.GetSelected())
		if index >= 0 && index < len(terminalColorSchemes) {
			a.settings.SetString("terminal-color-scheme", terminalColorSchemes[index])
		}
	})

	updateSFTPDirUI := func() {
		dir := a.sftpMountDir()
		if dir == "" {
			dialog.SFTPMountDirRow.SetSubtitle(locale.Get("Default (%v)", sftpmount.DefaultBaseDir()))
			dialog.SFTPMountDirClearButton.SetVisible(false)
			return
		}
		dialog.SFTPMountDirRow.SetSubtitle(dir)
		dialog.SFTPMountDirClearButton.SetVisible(true)
	}
	updateSFTPDirUI()

	gutil.Connect(dialog.SFTPMountDirClearButton, dialog.SFTPMountDirClearButton.ConnectClicked, func(gtk.Button) {
		a.settings.SetString("sftp-mount-dir", "")
		updateSFTPDirUI()
	})

	gutil.Connect(dialog.SFTPMountDirButton, dialog.SFTPMountDirButton.ConnectClicked, func(gtk.Button) {
		fileDialog := gtk.NewFileDialog()
		defer fileDialog.Unref()
		fileDialog.SetModal(true)
		fileDialog.SetTitle(locale.Get("Select SFTP Mount Directory"))
		if dir := a.sftpMountDir(); dir != "" {
			initial := gio.FileNewForPath(dir)
			fileDialog.SetInitialFolder(initial)
			gutil.Obj(initial).Unref()
		}
		fileDialog.SelectFolder(a.window(), nil, &gutil.AsyncCallback, gutil.Async(func(res *gio.AsyncResultBase) {
			folder, err := fileDialog.SelectFolderFinish(res)
			if err = gutil.Err(err); err != nil || folder == nil {
				if !gutil.ErrHasCode(err, int(gtk.DialogErrorDismissedValue)) {
					slog.Error("select sftp mount dir", "err", err)
				}
				return
			}
			a.settings.SetString("sftp-mount-dir", gutil.FilePath(folder))
			gutil.Obj(folder).Unref()
			updateSFTPDirUI()
		}))
	})

	dialog.PreferencesDialog.Present(a.parent())
	dialog.Widget().Unref() // Presented dialogs keep themselves alive.
}

// showAbout shows the app's about dialog.
func (a *App) showAbout() {
	dialog := adw.NewAboutDialog()
	defer dialog.Unref() // Presented dialogs keep themselves alive.
	dialog.SetDeveloperName("DeedleFake")
	dialog.SetCopyright("Copyright (c) 2025 DeedleFake")
	dialog.SetLicense(metadata.License())
	dialog.SetLicenseType(gtk.LicenseCustomValue)
	dialog.SetApplicationIcon(metadata.AppID)
	dialog.SetApplicationName("Trayscale")
	dialog.SetWebsite("https://github.com/DeedleFake/trayscale")
	dialog.SetIssueUrl("https://github.com/DeedleFake/trayscale/issues")

	rnv, rn := metadata.ReleaseNotes()
	dialog.SetReleaseNotesVersion(rnv)
	dialog.SetReleaseNotes(rn)

	if v, ok := metadata.Version(); ok {
		dialog.SetVersion(v)
	}

	dialog.Present(a.parent())
}

// exitNodeSelection returns how to pick an exit node when exit node
// use is turned on.
func (a *App) exitNodeSelection() tsutil.ExitNodeSelection {
	if a.settings == nil {
		return tsutil.SelectPreviousExitNode
	}
	return tsutil.ParseExitNodeSelection(gutil.SettingsString(a.settings, "exit-node-selection"))
}

func (a *App) terminalFont() string {
	if a == nil || a.settings == nil {
		return defaultTerminalFont
	}
	if f := gutil.SettingsString(a.settings, "terminal-font"); f != "" {
		return f
	}
	return defaultTerminalFont
}

func (a *App) terminalColorScheme() string {
	if a == nil || a.settings == nil {
		return defaultTerminalColorScheme
	}
	if s := gutil.SettingsString(a.settings, "terminal-color-scheme"); s != "" {
		return s
	}
	return defaultTerminalColorScheme
}

func (a *App) terminalTerm() string {
	if a == nil {
		return defaultTerminalTerm
	}
	if a.settings != nil {
		if t := gutil.SettingsString(a.settings, "terminal-term"); t != "" {
			return t
		}
		return defaultTerminalTerm
	}

	a.sshTermMu.Lock()
	t := a.sshTerm
	a.sshTermMu.Unlock()
	if t != "" {
		return t
	}
	return defaultTerminalTerm
}

func (a *App) setTerminalTerm(term string) {
	if a == nil {
		return
	}
	term = strings.TrimSpace(term)
	if term == "" {
		term = defaultTerminalTerm
	}
	if a.settings != nil {
		a.settings.SetString("terminal-term", term)
		return
	}

	a.sshTermMu.Lock()
	a.sshTerm = term
	a.sshTermMu.Unlock()
}

func (a *App) sftpMountDir() string {
	if a == nil || a.settings == nil {
		return ""
	}
	return gutil.SettingsString(a.settings, "sftp-mount-dir")
}

func (a *App) sshPeerUser(id tailcfg.StableNodeID) string {
	if a == nil || id == "" {
		return ""
	}
	if a.settings != nil {
		sshPeerUsers := a.settings.GetValue("ssh-peer-users")
		if sshPeerUsers != nil {
			defer sshPeerUsers.Unref()
			strType := glib.NewVariantType("s")
			defer strType.Free()
			if value := sshPeerUsers.LookupValue(string(id), strType); value != nil {
				defer value.Unref()
				return value.GetString(nil)
			}
		}
		return ""
	}

	a.sshUsersMu.Lock()
	defer a.sshUsersMu.Unlock()
	return a.sshUsers[id]
}

func (a *App) setSSHPeerUser(id tailcfg.StableNodeID, username string) {
	if a == nil || id == "" || username == "" {
		return
	}
	if a.settings == nil {
		a.sshUsersMu.Lock()
		if a.sshUsers == nil {
			a.sshUsers = make(map[tailcfg.StableNodeID]string)
		}
		a.sshUsers[id] = username
		a.sshUsersMu.Unlock()
		return
	}

	users := make(map[string]string)
	if sshPeerUsers := a.settings.GetValue("ssh-peer-users"); sshPeerUsers != nil {
		iter := sshPeerUsers.IterNew()
		for {
			entry := iter.NextValue()
			if entry == nil {
				break
			}
			key := entry.GetChildValue(0)
			value := entry.GetChildValue(1)
			users[key.GetString(nil)] = value.GetString(nil)
			key.Unref()
			value.Unref()
			entry.Unref()
		}
		iter.Free()
		sshPeerUsers.Unref()
	}
	users[string(id)] = username

	dictType := glib.NewVariantType("a{ss}")
	defer dictType.Free()
	builder := glib.NewVariantBuilder(dictType)
	for key, value := range users {
		builder.AddValue(glib.NewVariantDictEntry(glib.NewVariantString(key), glib.NewVariantString(value)))
	}
	a.settings.SetValue("ssh-peer-users", builder.End())
	builder.Unref()
}
