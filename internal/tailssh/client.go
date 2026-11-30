package tailssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
	"tailscale.com/tailcfg"
)

const (
	sshPort           = "22"
	dialTimeout       = 15 * time.Second
	keepaliveInterval = 30 * time.Second
	keepaliveRequest  = "keepalive@trayscale"
)

// Target describes a Tailscale peer to connect to via Tailscale SSH.
type Target struct {
	StableID        tailcfg.StableNodeID
	Hostname        string
	Addr            netip.Addr
	HostKeys        []string
	User            string
	OnServerMessage func(msg string)
}

// DialError is returned when an SSH handshake fails after the server sent
// one or more banner or interactive authentication messages.
type DialError struct {
	Err           error
	ServerMessage string
}

func (e *DialError) Error() string {
	if e.ServerMessage == "" {
		return e.Err.Error()
	}
	return fmt.Sprintf("%s: %s", e.Err, e.ServerMessage)
}

func (e *DialError) Unwrap() error {
	return e.Err
}

// ServerMessage returns any server-provided banner or authentication message
// attached to err.
func ServerMessage(err error) string {
	if dialError, isDialError := errors.AsType[*DialError](err); isDialError {
		return dialError.ServerMessage
	}
	return ""
}

// CheckModeHandler is invoked when Tailscale SSH requests additional
// browser-based Check Mode authentication at authURL.
type CheckModeHandler func(ctx context.Context, authURL string) error

// Client wraps an authenticated SSH client connection to a Tailscale peer.
type Client struct {
	target    Target
	sshClient *ssh.Client

	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// Dial connects to target on port 22, verifies its host key against
// target.HostKeys, authenticates using Tailscale SSH's passwordless or
// Check Mode interactive auth, and starts periodic keepalive requests.
func Dial(ctx context.Context, target Target, onCheck CheckModeHandler) (*Client, error) {
	if !target.Addr.IsValid() {
		return nil, errors.New("tailssh: target address is invalid")
	}
	if target.User == "" {
		return nil, errors.New("tailssh: target user is empty")
	}

	hostKeyCB, err := HostKeyCallback(target.HostKeys)
	if err != nil {
		return nil, err
	}

	addr := net.JoinHostPort(target.Addr.String(), sshPort)
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tailssh: dial %s: %w", addr, err)
	}

	return dialConn(ctx, conn, addr, target, hostKeyCB, onCheck)
}

func dialConn(ctx context.Context, conn net.Conn, addr string, target Target, hostKeyCB ssh.HostKeyCallback, onCheck CheckModeHandler) (*Client, error) {
	var msgMu sync.Mutex
	seenMsgs := make(map[string]struct{})
	var serverMsgs []string
	recordServerMessages := func(texts ...string) {
		var fresh []string
		msgMu.Lock()
		for _, text := range texts {
			normalized := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
			if normalized == "" {
				continue
			}
			if _, ok := seenMsgs[normalized]; ok {
				continue
			}
			seenMsgs[normalized] = struct{}{}
			serverMsgs = append(serverMsgs, normalized)
			fresh = append(fresh, normalized)
		}
		msgMu.Unlock()

		if target.OnServerMessage != nil {
			for _, msg := range fresh {
				target.OnServerMessage(msg)
			}
		}
	}

	var checkMu sync.Mutex
	var lastCheckURL string
	triggerCheck := func(texts ...string) error {
		if onCheck == nil {
			return nil
		}
		authURL, ok := ExtractCheckURL(texts...)
		if !ok {
			return nil
		}
		checkMu.Lock()
		duplicate := authURL == lastCheckURL
		if !duplicate {
			lastCheckURL = authURL
		}
		checkMu.Unlock()
		if duplicate {
			return nil
		}
		return onCheck(ctx, authURL)
	}

	config := &ssh.ClientConfig{
		User:            target.User,
		HostKeyCallback: hostKeyCB,
		Timeout:         dialTimeout,
		BannerCallback: func(message string) error {
			recordServerMessages(message)
			return triggerCheck(message)
		},
		Auth: []ssh.AuthMethod{
			ssh.KeyboardInteractive(func(_, instruction string, questions []string, _ []bool) ([]string, error) {
				inputs := make([]string, 0, 1+len(questions))
				inputs = append(inputs, instruction)
				inputs = append(inputs, questions...)
				recordServerMessages(inputs...)
				if err := triggerCheck(inputs...); err != nil {
					return nil, err
				}
				return make([]string, len(questions)), nil
			}),
		},
	}

	handshakeDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-handshakeDone:
		}
	}()

	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, config)
	close(handshakeDone)
	if err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("tailssh: ssh handshake canceled: %w", ctxErr)
		}
		baseErr := fmt.Errorf("tailssh: ssh handshake with %s: %w", addr, err)
		msgMu.Lock()
		combinedMsg := strings.Join(serverMsgs, "\n")
		msgMu.Unlock()
		if combinedMsg != "" {
			return nil, &DialError{
				Err:           baseErr,
				ServerMessage: combinedMsg,
			}
		}
		return nil, baseErr
	}

	c := &Client{
		target:    target,
		sshClient: ssh.NewClient(sshConn, chans, reqs),
		done:      make(chan struct{}),
	}
	go c.keepaliveLoop()
	return c, nil
}

// HostKeyCallback builds a strict ssh.HostKeyCallback from OpenSSH
// authorized-key formatted strings (such as tailcfg.Hostinfo.SSH_HostKeys).
// It returns an error if hostKeys contains no valid public keys.
func HostKeyCallback(hostKeys []string) (ssh.HostKeyCallback, error) {
	trusted := make([]ssh.PublicKey, 0, len(hostKeys))
	for _, raw := range hostKeys {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmed))
		if err != nil {
			continue
		}
		trusted = append(trusted, pub)
	}
	if len(trusted) == 0 {
		return nil, errors.New("tailssh: no trusted SSH host keys provided")
	}

	return func(hostname string, _ net.Addr, key ssh.PublicKey) error {
		if key == nil {
			return errors.New("tailssh: server presented nil host key")
		}
		marshaled := key.Marshal()
		for _, want := range trusted {
			if bytes.Equal(marshaled, want.Marshal()) {
				return nil
			}
		}
		return fmt.Errorf("tailssh: host key mismatch for %s (%s %s)", hostname, key.Type(), ssh.FingerprintSHA256(key))
	}, nil
}

// ExtractCheckURL scans texts for an https:// URL (such as a Tailscale SSH
// Check Mode login URL) and returns the first valid URL found.
func ExtractCheckURL(texts ...string) (string, bool) {
	for _, text := range texts {
		rest := text
		for {
			idx := strings.Index(rest, "https://")
			if idx < 0 {
				break
			}
			cand := rest[idx:]
			if end := strings.IndexFunc(cand, isURLDelimiter); end >= 0 {
				cand = cand[:end]
			}
			cand = strings.TrimRight(cand, ".,;:!?")
			if u, err := url.Parse(cand); err == nil && u.Scheme == "https" && u.Host != "" {
				return cand, true
			}
			rest = rest[idx+len("https://"):]
		}
	}
	return "", false
}

func isURLDelimiter(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(`"'<>()[]{}`, r)
}

func (c *Client) keepaliveLoop() {
	ticker := time.NewTicker(keepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			if _, _, err := c.sshClient.SendRequest(keepaliveRequest, true, nil); err != nil {
				return
			}
		}
	}
}

// SSHClient returns the underlying *ssh.Client.
func (c *Client) SSHClient() *ssh.Client {
	return c.sshClient
}

// Target returns the Target associated with this client.
func (c *Client) Target() Target {
	return c.target
}

// NewSession opens a new SSH session on the client connection.
func (c *Client) NewSession() (*Session, error) {
	sess, err := c.sshClient.NewSession()
	if err != nil {
		return nil, fmt.Errorf("tailssh: new session: %w", err)
	}
	return &Session{sess: sess}, nil
}

// Close stops the keepalive loop and closes the underlying SSH connection.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		close(c.done)
		if c.sshClient != nil {
			c.closeErr = c.sshClient.Close()
		}
	})
	return c.closeErr
}
