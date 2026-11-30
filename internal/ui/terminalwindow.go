package ui

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"deedles.dev/trayscale/internal/gobj"
	"deedles.dev/trayscale/internal/gutil"
	"deedles.dev/trayscale/internal/locale"
	"deedles.dev/trayscale/internal/tailssh"
	"tailscale.com/tailcfg"
)

var (
	//go:embed terminalwindow.ui
	terminalWindowXML string

	//go:embed terminaltab.ui
	terminalTabXML string
)

var terminalWindowClass = gobj.Widget[TerminalWindow](gobj.WidgetSpec{
	Name:     "TrayscaleTerminalWindow",
	Parent:   adw.WindowGLibType,
	Template: terminalWindowXML,
})

var terminalTabClass = gobj.Widget[TerminalTab](gobj.WidgetSpec{
	Name:     "TrayscaleTerminalTab",
	Parent:   gtk.BoxGLibType,
	Template: terminalTabXML,
})

// TerminalWindow is an independent multi-tab SSH terminal window.
type TerminalWindow struct {
	gobj.Base

	app *App

	Window       *adw.Window `gtk:"-"`
	ToastOverlay *adw.ToastOverlay
	NewTabButton *gtk.Button
	TabBar       *adw.TabBar
	TabView      *adw.TabView
}

// NewTerminalWindow constructs a new TerminalWindow.
func NewTerminalWindow(a *App) *TerminalWindow {
	win := terminalWindowClass.New()
	win.Window = adw.WindowNewFromInternalPtr(win.GoPointer())
	win.app = a
	if a != nil && a.app != nil {
		win.Window.SetApplication(&a.app.Application)
	}
	win.init()
	return win
}

func (win *TerminalWindow) init() {
	gutil.Connect(win.NewTabButton, win.NewTabButton.ConnectClicked, func(gtk.Button) {
		tab := win.activeTab()
		if tab == nil || win.app == nil {
			return
		}
		if _, err := win.OpenTab(tab.peer, tab.username, tab.termName); err != nil {
			win.Toast(err.Error())
		}
	})

	gutil.ConnectNotify(win.TabView, "selected-page", func() {
		win.syncActiveTab()
	})

	gutil.Connect(win.TabView, win.TabView.ConnectClosePage, func(_ adw.TabView, pagePtr uintptr) bool {
		page := adw.TabPageNewFromInternalPtr(pagePtr)
		if child := page.GetChild(); child != nil {
			if tab, ok := gobj.Lookup[TerminalTab](child); ok {
				tab.closeSession()
			}
			child.Unref()
		}
		win.TabView.ClosePageFinish(page, true)
		if win.TabView.GetNPages() == 0 {
			win.Window.Close()
		} else {
			win.syncActiveTab()
		}
		return true
	})
}

// OpenTab creates and connects a new terminal tab for peer, username, and termName.
func (win *TerminalWindow) OpenTab(peer tailcfg.NodeView, username, termName string) (*TerminalTab, error) {
	tab, err := NewTerminalTab(win.app, win, peer, username, termName)
	if err != nil {
		return nil, err
	}

	page := win.TabView.Append(tab.Widget())
	tab.Widget().Unref()
	page.SetTitle(tab.defaultTitle())
	win.TabView.SetSelectedPage(page)
	page.Unref()

	tab.connect()
	if tab.term != nil {
		tab.term.Widget().GrabFocus()
	}
	win.syncActiveTab()
	return tab, nil
}

func (win *TerminalWindow) activeTab() *TerminalTab {
	if win.TabView == nil {
		return nil
	}
	page := win.TabView.GetSelectedPage()
	if page == nil {
		return nil
	}
	defer page.Unref()

	child := page.GetChild()
	if child == nil {
		return nil
	}
	defer child.Unref()

	tab, _ := gobj.Lookup[TerminalTab](child)
	return tab
}

func (win *TerminalWindow) tabs() []*TerminalTab {
	if win.TabView == nil {
		return nil
	}
	n := win.TabView.GetNPages()
	out := make([]*TerminalTab, 0, n)
	for i := range n {
		page := win.TabView.GetNthPage(i)
		if page == nil {
			continue
		}
		child := page.GetChild()
		page.Unref()
		if child == nil {
			continue
		}
		if tab, ok := gobj.Lookup[TerminalTab](child); ok {
			out = append(out, tab)
		}
		child.Unref()
	}
	return out
}

func (win *TerminalWindow) syncActiveTab() {
	tab := win.activeTab()
	if tab == nil {
		win.Window.SetTitle(locale.Get("SSH Terminal"))
		win.NewTabButton.SetSensitive(false)
		return
	}

	title := tab.title()
	if title == "" {
		title = tab.defaultTitle()
	}
	win.Window.SetTitle(title)
	win.NewTabButton.SetSensitive(true)
}

// UpdateFont applies fontName to all open terminal tabs.
func (win *TerminalWindow) UpdateFont(fontName string) {
	for _, tab := range win.tabs() {
		if tab.term != nil {
			tab.term.SetFont(fontName)
		}
	}
}

// UpdateColorScheme applies scheme to all open terminal tabs.
func (win *TerminalWindow) UpdateColorScheme(scheme string) {
	for _, tab := range win.tabs() {
		if tab.term != nil {
			tab.term.SetColorScheme(scheme)
		}
	}
}

// Toast displays a transient message in the terminal window.
func (win *TerminalWindow) Toast(msg string) {
	if win.ToastOverlay == nil {
		return
	}
	toast := adw.NewToast(msg)
	toast.SetTimeout(3)
	win.ToastOverlay.AddToast(toast)
}

func (win *TerminalWindow) closeAllSessions() {
	for _, tab := range win.tabs() {
		tab.closeSession()
	}
}

// Dispose cleans up window sessions.
func (win *TerminalWindow) Dispose() {
	win.closeAllSessions()
}

// TerminalTab represents a single SSH terminal session inside a TerminalWindow.
type TerminalTab struct {
	gobj.Base

	app      *App
	win      *TerminalWindow
	peer     tailcfg.NodeView
	username string
	termName string

	Banner    *adw.Banner
	BodyBox   *gtk.Box
	Scrollbar *gtk.Scrollbar

	term *TerminalWidget

	mu         sync.Mutex
	disposed   bool
	connectGen uint64
	cancel     context.CancelFunc
	client     *tailssh.Client
	sess       *tailssh.Session
	writeCh    chan []byte
	writeDone  chan struct{}

	outMu         sync.Mutex
	pendingOut    []byte
	feedScheduled bool
}

// NewTerminalTab constructs a TerminalTab for peer, username, and termName.
func NewTerminalTab(a *App, win *TerminalWindow, peer tailcfg.NodeView, username, termName string) (*TerminalTab, error) {
	var fontName, colorScheme string
	if a != nil {
		fontName = a.terminalFont()
		colorScheme = a.terminalColorScheme()
		if termName == "" {
			termName = a.terminalTerm()
		}
	}
	if termName == "" {
		termName = defaultTerminalTerm
	}

	term, err := NewTerminalWidget(fontName, colorScheme, termName)
	if err != nil {
		return nil, err
	}

	tab := terminalTabClass.New()
	tab.app = a
	tab.win = win
	tab.peer = peer
	tab.username = username
	tab.termName = termName
	tab.term = term

	tab.Scrollbar.SetAdjustment(term.Adjustment())
	tab.BodyBox.Prepend(term.Widget())

	term.OnWritePTY = func(data []byte) {
		tab.writePTY(data)
	}
	term.OnTitleChanged = func(title string) {
		tab.updateTitle(title)
	}
	term.OnResize = func(cols, rows uint16) {
		tab.mu.Lock()
		sess := tab.sess
		tab.mu.Unlock()
		if sess != nil {
			go func() {
				_ = sess.Resize(int(cols), int(rows))
			}()
		}
	}
	term.OnNewTab = func() {
		if tab.win != nil {
			if _, err := tab.win.OpenTab(tab.peer, tab.username, tab.termName); err != nil {
				tab.win.Toast(err.Error())
			}
		}
	}
	term.OnCloseTab = func() {
		if tab.win == nil || tab.win.TabView == nil {
			return
		}
		if page := tab.win.TabView.GetPage(tab.Widget()); page != nil {
			tab.win.TabView.ClosePage(page)
			page.Unref()
		}
	}

	gutil.Connect(tab.Banner, tab.Banner.ConnectButtonClicked, func(adw.Banner) {
		tab.connect()
		if tab.term != nil {
			tab.term.Widget().GrabFocus()
		}
	})

	return tab, nil
}

func (tab *TerminalTab) defaultTitle() string {
	host := peerName(tab.peer)
	if tab.username == "" {
		return host
	}
	return tab.username + "@" + host
}

func (tab *TerminalTab) title() string {
	if tab.term == nil {
		return ""
	}
	return tab.term.Title()
}

func (tab *TerminalTab) updateTitle(title string) {
	if tab.win == nil || tab.win.TabView == nil {
		return
	}
	if title == "" {
		title = tab.defaultTitle()
	}
	if page := tab.win.TabView.GetPage(tab.Widget()); page != nil {
		page.SetTitle(title)
		page.Unref()
	}
	if tab.win.activeTab() == tab {
		tab.win.Window.SetTitle(title)
	}
}

func (tab *TerminalTab) showBanner(msg string, showReconnect bool) {
	if tab.disposed || tab.Banner == nil {
		return
	}
	tab.Banner.SetTitle(msg)
	if showReconnect {
		tab.Banner.SetButtonLabel(locale.Get("Reconnect"))
	} else {
		tab.Banner.SetButtonLabel("")
	}
	tab.Banner.SetRevealed(true)
}

func (tab *TerminalTab) hideBanner() {
	if tab.disposed || tab.Banner == nil {
		return
	}
	tab.Banner.SetRevealed(false)
}

func normalizeTerminalText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\n", "\r\n")
	if s != "" && !strings.HasSuffix(s, "\r\n") {
		s += "\r\n"
	}
	return s
}

func singleLineSummary(s string) string {
	collapsed := strings.Join(strings.Fields(s), " ")
	const maxRunes = 120
	runes := []rune(collapsed)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes-3]) + "..."
	}
	return collapsed
}

func singleLineBannerError(err error) string {
	if msg := tailssh.ServerMessage(err); msg != "" {
		return singleLineSummary(msg)
	}
	return singleLineSummary(err.Error())
}

func (tab *TerminalTab) feedMessage(msg string) {
	if tab.disposed || tab.term == nil || msg == "" {
		return
	}
	tab.term.Feed([]byte(normalizeTerminalText(msg)))
}

func (tab *TerminalTab) connect() {
	tab.closeSession()

	tab.mu.Lock()
	if tab.disposed {
		tab.mu.Unlock()
		return
	}
	tab.connectGen++
	gen := tab.connectGen
	ctx, cancel := context.WithCancel(context.Background())
	tab.cancel = cancel
	cols, rows := defaultCols, defaultRows
	if tab.term != nil {
		c, r := tab.term.ColsRows()
		if c > 0 && r > 0 {
			cols, rows = int(c), int(r)
		}
	}
	tab.mu.Unlock()

	target, err := peerSSHTarget(tab.peer, tab.username)
	if err != nil {
		tab.feedMessage(err.Error())
		tab.showBanner(singleLineBannerError(err), true)
		cancel()
		return
	}

	var msgMu sync.Mutex
	var echoedMsgs []string
	target.OnServerMessage = func(msg string) {
		if tab.isStale(gen) {
			return
		}
		trimmed := strings.TrimSpace(strings.ReplaceAll(msg, "\r\n", "\n"))
		if trimmed == "" {
			return
		}
		msgMu.Lock()
		echoedMsgs = append(echoedMsgs, trimmed)
		msgMu.Unlock()
		tab.enqueueOutput([]byte(normalizeTerminalText(trimmed)))
	}

	tab.showBanner(locale.Get("Connecting to %v...", tab.defaultTitle()), false)

	var checkHandler tailssh.CheckModeHandler
	if tab.app != nil {
		checkHandler = tab.app.checkModeHandler(peerName(tab.peer))
	}

	go func() {
		client, err := tailssh.Dial(ctx, target, checkHandler)
		if err != nil {
			cancel()
			gutil.IdleAdd(func() {
				if tab.isStale(gen) {
					return
				}
				if !errors.Is(err, context.Canceled) {
					slog.Error("ssh dial failed", "peer", target.Hostname, "err", err)
					tab.flushOutput()
					serverMsg := tailssh.ServerMessage(err)
					msgMu.Lock()
					alreadyEchoed := strings.Join(echoedMsgs, "\n")
					msgMu.Unlock()
					if serverMsg != "" && serverMsg != alreadyEchoed {
						tab.feedMessage(serverMsg)
					}
					summaryErr := err
					if serverMsg != "" {
						if unwrapped := errors.Unwrap(err); unwrapped != nil {
							summaryErr = unwrapped
						}
					}
					tab.feedMessage(locale.Get("Connection failed: %v", summaryErr))
					tab.showBanner(locale.Get("Connection failed: %v", singleLineBannerError(err)), true)
				}
			})
			return
		}

		sess, err := client.NewSession()
		if err != nil {
			_ = client.Close()
			cancel()
			gutil.IdleAdd(func() {
				if tab.isStale(gen) {
					return
				}
				slog.Error("ssh session failed", "peer", target.Hostname, "err", err)
				tab.flushOutput()
				tab.feedMessage(locale.Get("Session failed: %v", err))
				tab.showBanner(locale.Get("Session failed: %v", singleLineBannerError(err)), true)
			})
			return
		}

		termName := tab.termName
		if termName == "" {
			termName = defaultTerminalTerm
		}
		stdin, stdout, err := sess.StartShell(cols, rows, termName)
		if err != nil {
			_ = sess.Close()
			_ = client.Close()
			cancel()
			gutil.IdleAdd(func() {
				if tab.isStale(gen) {
					return
				}
				slog.Error("ssh start shell failed", "peer", target.Hostname, "err", err)
				tab.flushOutput()
				tab.feedMessage(locale.Get("Failed to start shell: %v", err))
				tab.showBanner(locale.Get("Failed to start shell: %v", singleLineBannerError(err)), true)
			})
			return
		}

		writeCh := make(chan []byte, 256)
		writeDone := make(chan struct{})

		tab.mu.Lock()
		if tab.disposed || tab.connectGen != gen {
			tab.mu.Unlock()
			close(writeDone)
			_ = stdin.Close()
			_ = sess.Close()
			_ = client.Close()
			cancel()
			return
		}
		tab.client = client
		tab.sess = sess
		tab.writeCh = writeCh
		tab.writeDone = writeDone
		tab.mu.Unlock()

		gutil.IdleAdd(func() {
			if tab.isStale(gen) {
				return
			}
			tab.hideBanner()
			if tab.term != nil {
				c, r := tab.term.ColsRows()
				if int(c) != cols || int(r) != rows {
					go func() {
						_ = sess.Resize(int(c), int(r))
					}()
				}
				tab.term.Widget().GrabFocus()
			}
		})

		go tab.writeLoop(stdin, writeCh, writeDone, sess)
		tab.readLoop(gen, stdout, sess, client, writeDone, cancel)
	}()
}

func (tab *TerminalTab) isStale(gen uint64) bool {
	tab.mu.Lock()
	defer tab.mu.Unlock()
	return tab.disposed || tab.connectGen != gen
}

func (tab *TerminalTab) writePTY(data []byte) {
	if len(data) == 0 {
		return
	}
	cp := make([]byte, len(data))
	copy(cp, data)

	tab.mu.Lock()
	ch := tab.writeCh
	done := tab.writeDone
	tab.mu.Unlock()
	if ch == nil || done == nil {
		return
	}

	select {
	case ch <- cp:
	case <-done:
	default:
	}
}

func (tab *TerminalTab) writeLoop(stdin io.WriteCloser, ch <-chan []byte, done <-chan struct{}, sess *tailssh.Session) {
	defer func() {
		_ = stdin.Close()
	}()
	for {
		select {
		case <-done:
			return
		case data := <-ch:
			if _, err := stdin.Write(data); err != nil {
				_ = sess.Close()
				return
			}
		}
	}
}

func (tab *TerminalTab) readLoop(gen uint64, stdout io.Reader, sess *tailssh.Session, client *tailssh.Client, writeDone chan struct{}, cancel context.CancelFunc) {
	defer func() {
		cancel()
		tab.mu.Lock()
		if tab.connectGen == gen && tab.writeDone == writeDone {
			close(writeDone)
			tab.writeDone = nil
			tab.writeCh = nil
			tab.sess = nil
			tab.client = nil
		}
		tab.mu.Unlock()
		_ = sess.Close()
		_ = client.Close()
	}()

	buf := make([]byte, 32*1024)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			tab.enqueueOutput(buf[:n])
		}
		if err != nil {
			waitErr := sess.Wait()
			gutil.IdleAdd(func() {
				if tab.isStale(gen) {
					return
				}
				if waitErr != nil && !errors.Is(waitErr, io.EOF) {
					tab.showBanner(locale.Get("Session closed: %v", waitErr), true)
				} else {
					tab.showBanner(locale.Get("SSH session disconnected"), true)
				}
			})
			return
		}
	}
}

func (tab *TerminalTab) enqueueOutput(chunk []byte) {
	for {
		tab.outMu.Lock()
		backlog := len(tab.pendingOut)
		if backlog < 1<<20 {
			tab.pendingOut = append(tab.pendingOut, chunk...)
			needSchedule := !tab.feedScheduled
			if needSchedule {
				tab.feedScheduled = true
			}
			tab.outMu.Unlock()
			if needSchedule {
				gutil.IdleAdd(tab.flushOutput)
			}
			return
		}
		tab.outMu.Unlock()
		if tab.disposed {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (tab *TerminalTab) flushOutput() {
	tab.outMu.Lock()
	data := tab.pendingOut
	tab.pendingOut = nil
	tab.feedScheduled = false
	tab.outMu.Unlock()

	if tab.disposed || tab.term == nil || len(data) == 0 {
		return
	}
	tab.term.Feed(data)
}

func (tab *TerminalTab) closeSession() {
	tab.mu.Lock()
	tab.connectGen++
	cancel := tab.cancel
	tab.cancel = nil
	sess := tab.sess
	tab.sess = nil
	client := tab.client
	tab.client = nil
	writeDone := tab.writeDone
	tab.writeDone = nil
	tab.writeCh = nil
	tab.mu.Unlock()

	if writeDone != nil {
		close(writeDone)
	}
	if cancel != nil {
		cancel()
	}
	if sess != nil {
		_ = sess.Close()
	}
	if client != nil {
		_ = client.Close()
	}
}

// Dispose releases the tab's SSH session and TerminalWidget reference.
func (tab *TerminalTab) Dispose() {
	tab.mu.Lock()
	already := tab.disposed
	tab.disposed = true
	tab.mu.Unlock()
	if already {
		return
	}

	tab.closeSession()
	if tab.term != nil {
		tab.term.Widget().Unref()
		tab.term = nil
	}
}
