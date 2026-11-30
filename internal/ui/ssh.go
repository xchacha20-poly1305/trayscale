package ui

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"os/user"
	"strings"
	"sync"
	"time"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gio"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"deedles.dev/trayscale/internal/ghosttyvt"
	"deedles.dev/trayscale/internal/gutil"
	"deedles.dev/trayscale/internal/locale"
	"deedles.dev/trayscale/internal/sftpmount"
	"deedles.dev/trayscale/internal/tailssh"
	"tailscale.com/tailcfg"
)

func (a *App) ensureSFTPManager() *sftpmount.Manager {
	a.sftpMu.Lock()
	if a.sftpMgr == nil {
		mgr := sftpmount.NewManager()
		mgr.OnChange(func() {
			gutil.IdleAdd(a.refreshSFTPUI)
		})
		a.sftpMgr = mgr
	}
	if a.sftpBusyPeers == nil {
		a.sftpBusyPeers = make(map[tailcfg.StableNodeID]bool)
	}
	if a.sftpClients == nil {
		a.sftpClients = make(map[tailcfg.StableNodeID]*tailssh.Client)
	}
	mgr := a.sftpMgr
	a.sftpMu.Unlock()
	return mgr
}

func (a *App) sftpMountInfo(peerID tailcfg.StableNodeID) (*sftpmount.MountInfo, bool) {
	if a == nil || peerID == "" {
		return nil, false
	}
	a.sftpMu.Lock()
	mgr := a.sftpMgr
	a.sftpMu.Unlock()
	if mgr == nil {
		return nil, false
	}
	return mgr.Get(peerID)
}

func (a *App) isSFTPBusy(peerID tailcfg.StableNodeID) bool {
	if a == nil || peerID == "" {
		return false
	}
	a.sftpMu.Lock()
	defer a.sftpMu.Unlock()
	return a.sftpBusyPeers[peerID]
}

func (a *App) setSFTPBusy(peerID tailcfg.StableNodeID, busy bool) {
	a.sftpMu.Lock()
	if a.sftpBusyPeers == nil {
		a.sftpBusyPeers = make(map[tailcfg.StableNodeID]bool)
	}
	if busy {
		a.sftpBusyPeers[peerID] = true
	} else {
		delete(a.sftpBusyPeers, peerID)
	}
	a.sftpMu.Unlock()
}

func (a *App) closeSFTPClient(peerID tailcfg.StableNodeID) {
	a.sftpMu.Lock()
	client := a.sftpClients[peerID]
	delete(a.sftpClients, peerID)
	a.sftpMu.Unlock()
	if client != nil {
		_ = client.Close()
	}
}

func (a *App) closeAllSFTPClients() {
	a.sftpMu.Lock()
	clients := make([]*tailssh.Client, 0, len(a.sftpClients))
	for id, c := range a.sftpClients {
		clients = append(clients, c)
		delete(a.sftpClients, id)
	}
	a.sftpMu.Unlock()

	for _, c := range clients {
		_ = c.Close()
	}
}

func (a *App) refreshSFTPUI() {
	if a == nil {
		return
	}
	a.sftpMu.Lock()
	mgr := a.sftpMgr
	var stale []*tailssh.Client
	if mgr != nil {
		for id, c := range a.sftpClients {
			if a.sftpBusyPeers[id] {
				continue
			}
			if _, ok := mgr.Get(id); !ok {
				stale = append(stale, c)
				delete(a.sftpClients, id)
			}
		}
	}
	a.sftpMu.Unlock()

	for _, c := range stale {
		go func(client *tailssh.Client) {
			_ = client.Close()
		}(c)
	}

	if a.win != nil {
		for _, page := range a.win.pages {
			if p, ok := page.(*PeerPage); ok {
				p.updateSSH()
			}
		}
	}
}

func (a *App) activeDialogParent() (*gtk.Window, *gtk.Widget) {
	if a != nil && a.termWin != nil && a.termWin.Window.IsActive() {
		return &a.termWin.Window.Window, &a.termWin.Window.Widget
	}
	if w := a.window(); w != nil {
		return w, &w.Widget
	}
	if a != nil && a.termWin != nil {
		return &a.termWin.Window.Window, &a.termWin.Window.Widget
	}
	return nil, &gtk.Widget{}
}

func (a *App) sshErrorDialog(heading, body string) {
	dialog := adw.NewAlertDialog(heading, body)
	dialog.AddResponse("close", locale.Get("_Close"))
	dialog.SetCloseResponse("close")
	dialog.SetDefaultResponse("close")
	_, parentWidget := a.activeDialogParent()
	dialog.Present(parentWidget)
	dialog.Unref()
}

func (a *App) showSFTPError(err error) {
	if serverMsg := tailssh.ServerMessage(err); serverMsg != "" {
		a.sshErrorDialog(locale.Get("Failed to Mount SFTP"), serverMsg)
		return
	}
	a.sshToast(locale.Get("Failed to mount SFTP: %v", err))
}

func (a *App) sshToast(msg string) {
	gutil.IdleAdd(func() {
		if a.termWin != nil && a.termWin.Window.IsActive() {
			a.termWin.Toast(msg)
			return
		}
		if a.win != nil {
			a.win.Toast(msg)
			return
		}
		if a.termWin != nil {
			a.termWin.Toast(msg)
		}
	})
}

func defaultSSHUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if env := os.Getenv("USER"); env != "" {
		return env
	}
	return "root"
}

func (a *App) promptSSHUser(peer tailcfg.NodeView, onConfirm func(username string)) {
	if !peer.Valid() {
		return
	}
	initial := a.sshPeerUser(peer.StableID())
	if initial == "" {
		initial = defaultSSHUsername()
	}

	Prompt{
		Heading:     locale.Get("SSH to %v", peerName(peer)),
		Body:        locale.Get("Enter the remote username:"),
		Placeholder: locale.Get("Username"),
		Purpose:     gtk.InputPurposeFreeFormValue,
		Responses: []PromptResponse{
			{ID: "cancel", Label: locale.Get("_Cancel")},
			{ID: "connect", Label: locale.Get("_Connect"), Appearance: adw.ResponseSuggestedValue, Default: true},
		},
	}.Show(a, initial, func(response, val string) {
		if response != "connect" {
			return
		}
		username := strings.TrimSpace(val)
		if username == "" {
			a.sshToast(locale.Get("Username cannot be empty"))
			return
		}
		a.setSSHPeerUser(peer.StableID(), username)
		onConfirm(username)
	})
}

func (a *App) promptSSHConnect(peer tailcfg.NodeView, onConfirm func(username, termName string)) {
	if !peer.Valid() {
		return
	}
	initialUser := a.sshPeerUser(peer.StableID())
	if initialUser == "" {
		initialUser = defaultSSHUsername()
	}
	initialTerm := a.terminalTerm()

	box := gtk.NewBox(gtk.OrientationVerticalValue, 8)
	list := gtk.NewListBox()
	list.AddCssClass("boxed-list")
	list.SetSelectionMode(gtk.SelectionNoneValue)

	userRow := adw.NewEntryRow()
	userRow.SetTitle(locale.Get("Username"))
	userRow.SetText(initialUser)

	termRow := adw.NewEntryRow()
	termRow.SetTitle(locale.Get("TERM"))
	termRow.SetText(initialTerm)

	list.Append(&userRow.Widget)
	userRow.Unref()
	list.Append(&termRow.Widget)
	termRow.Unref()
	box.Append(&list.Widget)
	list.Unref()

	dialog := adw.NewAlertDialog(locale.Get("SSH to %v", peerName(peer)), "")
	dialog.SetExtraChild(&box.Widget)
	box.Unref()
	dialog.AddResponse("cancel", locale.Get("_Cancel"))
	dialog.SetCloseResponse("cancel")
	dialog.AddResponse("connect", locale.Get("_Connect"))
	dialog.SetResponseAppearance("connect", adw.ResponseSuggestedValue)
	dialog.SetDefaultResponse("connect")

	var once sync.Once
	submit := func() {
		once.Do(func() {
			username := strings.TrimSpace(userRow.GetText())
			if username == "" {
				a.sshToast(locale.Get("Username cannot be empty"))
				return
			}
			termName := strings.TrimSpace(termRow.GetText())
			if termName == "" {
				termName = defaultTerminalTerm
			}
			a.setSSHPeerUser(peer.StableID(), username)
			a.setTerminalTerm(termName)
			onConfirm(username, termName)
		})
	}

	gutil.Connect(dialog, dialog.ConnectResponse, func(_ adw.AlertDialog, response string) {
		if response == "connect" {
			submit()
		}
	})
	onActivate := func(adw.EntryRow) {
		defer dialog.Close()
		submit()
	}
	gutil.Connect(userRow, userRow.ConnectEntryActivated, onActivate)
	gutil.Connect(termRow, termRow.ConnectEntryActivated, onActivate)

	_, parentWidget := a.activeDialogParent()
	dialog.Present(parentWidget)
	dialog.Unref()
}

func (a *App) checkModeHandler(peerLabel string) tailssh.CheckModeHandler {
	return func(ctx context.Context, authURL string) error {
		done := make(chan bool, 1)
		var once sync.Once
		finish := func(ok bool) {
			once.Do(func() {
				done <- ok
			})
		}

		var dlgMu sync.Mutex
		var dlg *adw.AlertDialog
		var unrefOnce sync.Once

		gutil.IdleAdd(func() {
			if ctx.Err() != nil {
				finish(false)
				return
			}
			d := adw.NewAlertDialog(
				locale.Get("Tailscale SSH Check Required"),
				locale.Get("Additional verification is required to connect to %v. Open the verification URL in your browser to continue.", peerLabel),
			)
			d.AddResponse("cancel", locale.Get("_Cancel"))
			d.SetCloseResponse("cancel")
			d.AddResponse("open", locale.Get("_Open in Browser"))
			d.SetResponseAppearance("open", adw.ResponseSuggestedValue)
			d.SetDefaultResponse("open")

			// Extra ref protects ForceClose if ctx cancels while dialog is open.
			d.Ref()
			dlgMu.Lock()
			dlg = d
			dlgMu.Unlock()

			gutil.Connect(d, d.ConnectResponse, func(_ adw.AlertDialog, response string) {
				if response == "open" {
					a.launchURI(authURL)
					finish(true)
				} else {
					finish(false)
				}
				dlgMu.Lock()
				dlg = nil
				dlgMu.Unlock()
				unrefOnce.Do(d.Unref)
			})

			_, parentWidget := a.activeDialogParent()
			d.Present(parentWidget)
			d.Unref()
		})

		select {
		case ok := <-done:
			if !ok {
				return context.Canceled
			}
			return nil
		case <-ctx.Done():
			dlgMu.Lock()
			d := dlg
			dlg = nil
			dlgMu.Unlock()
			if d != nil {
				gutil.IdleAdd(func() {
					d.ForceClose()
					unrefOnce.Do(d.Unref)
				})
			}
			return ctx.Err()
		}
	}
}

func peerSSHTarget(peer tailcfg.NodeView, username string) (tailssh.Target, error) {
	if !peer.Valid() {
		return tailssh.Target{}, errors.New("peer is unavailable")
	}
	var addr netip.Addr
	for _, p := range peer.Addresses().All() {
		a := p.Addr()
		if !a.IsValid() {
			continue
		}
		if a.Is4() {
			addr = a
			break
		}
		if !addr.IsValid() {
			addr = a
		}
	}
	if !addr.IsValid() {
		return tailssh.Target{}, errors.New("peer has no valid Tailscale IP address")
	}

	return tailssh.Target{
		StableID: peer.StableID(),
		Hostname: peer.Hostinfo().Hostname(),
		Addr:     addr,
		HostKeys: peer.Hostinfo().SSH_HostKeys().AsSlice(),
		User:     username,
	}, nil
}

func (a *App) connectSSH(peer tailcfg.NodeView) {
	if !ghosttyvt.Available() {
		a.sshToast(locale.Get("libghostty-vt.so is not installed"))
		return
	}
	if !peer.Valid() || !peer.Online().Get() || !peer.Hostinfo().TailscaleSSHEnabled() {
		return
	}
	a.promptSSHConnect(peer, func(username, termName string) {
		a.openSSHTab(peer, username, termName)
	})
}

func (a *App) openSSHTab(peer tailcfg.NodeView, username, termName string) {
	if !ghosttyvt.Available() {
		a.sshToast(locale.Get("libghostty-vt.so is not installed"))
		return
	}
	if a.termWin == nil {
		a.termWin = NewTerminalWindow(a)
		gutil.Connect(a.termWin.Window, a.termWin.Window.ConnectCloseRequest, func(gtk.Window) bool {
			win := a.termWin
			a.termWin = nil
			win.closeAllSessions()
			gutil.IdleAdd(win.Widget().Unref)
			return false
		})
	}
	if _, err := a.termWin.OpenTab(peer, username, termName); err != nil {
		slog.Error("open ssh terminal tab", "err", err)
		a.sshToast(locale.Get("Failed to open SSH terminal: %v", err))
		if a.termWin.TabView.GetNPages() == 0 {
			a.termWin.Window.Close()
		}
		return
	}
	a.termWin.Window.Present()
}

func (a *App) toggleSFTPMount(peer tailcfg.NodeView) {
	if !peer.Valid() {
		return
	}
	id := peer.StableID()
	if a.isSFTPBusy(id) {
		return
	}

	mgr := a.ensureSFTPManager()
	if _, mounted := mgr.Get(id); mounted {
		a.setSFTPBusy(id, true)
		a.refreshSFTPUI()
		go func() {
			err := mgr.Unmount(id)
			if err == nil {
				a.closeSFTPClient(id)
			}
			gutil.IdleAdd(func() {
				a.setSFTPBusy(id, false)
				a.refreshSFTPUI()
				if err != nil {
					slog.Error("sftp unmount failed", "peer", id, "err", err)
					a.sshToast(locale.Get("Failed to unmount SFTP: %v", err))
				}
			})
		}()
		return
	}

	if !peer.Online().Get() || !peer.Hostinfo().TailscaleSSHEnabled() {
		return
	}
	a.promptSSHUser(peer, func(username string) {
		a.mountSFTP(peer, username)
	})
}

func (a *App) mountSFTP(peer tailcfg.NodeView, username string) {
	id := peer.StableID()
	target, err := peerSSHTarget(peer, username)
	if err != nil {
		a.sshToast(err.Error())
		return
	}

	mgr := a.ensureSFTPManager()
	baseDir := a.sftpMountDir()
	label := peerName(peer)

	a.setSFTPBusy(id, true)
	a.refreshSFTPUI()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		client, dialErr := tailssh.Dial(ctx, target, a.checkModeHandler(label))
		if dialErr != nil {
			gutil.IdleAdd(func() {
				a.setSFTPBusy(id, false)
				a.refreshSFTPUI()
				if !errors.Is(dialErr, context.Canceled) {
					slog.Error("sftp ssh dial failed", "peer", label, "err", dialErr)
					a.showSFTPError(dialErr)
				}
			})
			return
		}

		info, mountErr := mgr.Mount(ctx, client, id, peer.Hostinfo().Hostname(), baseDir)
		if mountErr != nil {
			_ = client.Close()
			gutil.IdleAdd(func() {
				a.setSFTPBusy(id, false)
				a.refreshSFTPUI()
				slog.Error("sftp mount failed", "peer", label, "err", mountErr)
				a.showSFTPError(mountErr)
			})
			return
		}

		a.sftpMu.Lock()
		prev := a.sftpClients[id]
		a.sftpClients[id] = client
		a.sftpMu.Unlock()
		if prev != nil && prev != client {
			_ = prev.Close()
		}

		gutil.IdleAdd(func() {
			a.setSFTPBusy(id, false)
			a.refreshSFTPUI()
			a.sshToast(locale.Get("Mounted SFTP at %v", info.MountPoint))
		})
	}()
}

func (a *App) openSFTPMount(peer tailcfg.NodeView) {
	if !peer.Valid() {
		return
	}
	info, ok := a.sftpMountInfo(peer.StableID())
	if !ok {
		return
	}

	file := gio.FileNewForPath(info.OpenPath)
	launcher := gtk.NewFileLauncher(file)
	parentWin, _ := a.activeDialogParent()
	launcher.Launch(parentWin, nil, &gutil.AsyncCallback, gutil.Async(func(res *gio.AsyncResultBase) {
		if _, err := launcher.LaunchFinish(res); gutil.Err(err) != nil {
			slog.Warn("open sftp folder via FileLauncher failed, falling back to URI", "path", info.OpenPath, "err", err)
			a.launchURI("file://" + info.OpenPath)
		}
	}))
	launcher.Unref()
	gutil.Obj(file).Unref()
}
