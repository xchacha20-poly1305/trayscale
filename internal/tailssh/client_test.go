package tailssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func generateTestKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(priv)
	require.NoError(t, err)
	authorized := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	return signer, authorized
}

func TestHostKeyCallback(t *testing.T) {
	signer1, auth1 := generateTestKey(t)
	signer2, auth2 := generateTestKey(t)
	signer3, _ := generateTestKey(t)

	t.Run("empty keys rejected", func(t *testing.T) {
		cb, err := HostKeyCallback(nil)
		require.Error(t, err)
		require.Nil(t, cb)

		cb, err = HostKeyCallback([]string{"", "   "})
		require.Error(t, err)
		require.Nil(t, cb)
	})

	t.Run("malformed keys rejected", func(t *testing.T) {
		cb, err := HostKeyCallback([]string{"not-a-valid-key"})
		require.Error(t, err)
		require.Nil(t, cb)
	})

	t.Run("valid key accepted", func(t *testing.T) {
		cb, err := HostKeyCallback([]string{"invalid-ignored", auth1 + " comment\n", auth2})
		require.NoError(t, err)
		require.NotNil(t, cb)

		addr := &net.TCPAddr{IP: net.ParseIP("100.64.0.1"), Port: 22}
		require.NoError(t, cb("peer:22", addr, signer1.PublicKey()))
		require.NoError(t, cb("peer:22", addr, signer2.PublicKey()))
	})

	t.Run("mismatched or nil key rejected", func(t *testing.T) {
		cb, err := HostKeyCallback([]string{auth1})
		require.NoError(t, err)

		addr := &net.TCPAddr{IP: net.ParseIP("100.64.0.1"), Port: 22}
		err = cb("peer:22", addr, signer3.PublicKey())
		require.Error(t, err)
		require.Contains(t, err.Error(), "mismatch")

		err = cb("peer:22", addr, nil)
		require.Error(t, err)
	})
}

func TestExtractCheckURL(t *testing.T) {
	tests := []struct {
		name  string
		texts []string
		want  string
		ok    bool
	}{
		{
			name:  "tailscale check mode instruction",
			texts: []string{"# To authenticate, visit:\n#\thttps://login.tailscale.com/a/abc123def\n"},
			want:  "https://login.tailscale.com/a/abc123def",
			ok:    true,
		},
		{
			name:  "url in question with trailing punctuation",
			texts: []string{"", "Please open (https://login.tailscale.com/a/xyz789?foo=1&bar=2)."},
			want:  "https://login.tailscale.com/a/xyz789?foo=1&bar=2",
			ok:    true,
		},
		{
			name:  "http ignored",
			texts: []string{"http://login.tailscale.com/a/123"},
			want:  "",
			ok:    false,
		},
		{
			name:  "malformed https followed by valid https",
			texts: []string{"prefix https:// then https://auth.example.com/check"},
			want:  "https://auth.example.com/check",
			ok:    true,
		},
		{
			name:  "no url",
			texts: []string{"Password:", "Verification code:"},
			want:  "",
			ok:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ExtractCheckURL(tc.texts...)
			require.Equal(t, tc.ok, ok)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDialValidation(t *testing.T) {
	_, authKey := generateTestKey(t)

	_, err := Dial(t.Context(), Target{User: "alice", HostKeys: []string{authKey}}, nil)
	require.Error(t, err)

	_, err = Dial(t.Context(), Target{Addr: netip.MustParseAddr("100.64.0.1"), HostKeys: []string{authKey}}, nil)
	require.Error(t, err)

	_, err = Dial(t.Context(), Target{Addr: netip.MustParseAddr("100.64.0.1"), User: "alice"}, nil)
	require.Error(t, err)
}

func TestDialConnCheckModeAndHostKey(t *testing.T) {
	hostSigner, hostAuthKey := generateTestKey(t)
	otherSigner, otherAuthKey := generateTestKey(t)

	startTestServer := func(t *testing.T, srvCfg *ssh.ServerConfig) (net.Conn, string) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })

		go func() {
			sConn, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() { _ = sConn.Close() }()
			sshConn, chans, reqs, err := ssh.NewServerConn(sConn, srvCfg)
			if err != nil {
				return
			}
			defer func() { _ = sshConn.Close() }()
			go ssh.DiscardRequests(reqs)
			for newCh := range chans {
				if newCh.ChannelType() != "session" {
					_ = newCh.Reject(ssh.Prohibited, "unsupported channel")
					continue
				}
				ch, chReqs, err := newCh.Accept()
				if err != nil {
					continue
				}
				go func() {
					defer func() { _ = ch.Close() }()
					for req := range chReqs {
						switch req.Type {
						case "pty-req", "window-change":
							if req.WantReply {
								_ = req.Reply(true, nil)
							}
						case "shell":
							if req.WantReply {
								_ = req.Reply(true, nil)
							}
							_, _ = ch.Write([]byte("hello-shell\r\n"))
							go func() {
								_, _ = io.Copy(io.Discard, ch)
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
								_ = ch.Close()
							}()
						default:
							if req.WantReply {
								_ = req.Reply(false, nil)
							}
						}
					}
				}()
			}
		}()

		cConn, err := net.Dial("tcp", ln.Addr().String())
		require.NoError(t, err)
		return cConn, ln.Addr().String()
	}

	t.Run("keyboard-interactive check mode", func(t *testing.T) {
		srvCfg := &ssh.ServerConfig{
			KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
				_, err := client(
					"Tailscale SSH",
					"To authenticate, visit:\n\thttps://login.tailscale.com/a/check123\n",
					nil,
					nil,
				)
				if err != nil {
					return nil, err
				}
				return &ssh.Permissions{}, nil
			},
		}
		srvCfg.AddHostKey(hostSigner)

		conn, addr := startTestServer(t, srvCfg)
		target := Target{
			Hostname: "test-peer",
			Addr:     netip.MustParseAddr("100.64.0.2"),
			HostKeys: []string{hostAuthKey},
			User:     "alice",
		}
		hkcb, err := HostKeyCallback(target.HostKeys)
		require.NoError(t, err)

		var gotURL string
		client, err := dialConn(t.Context(), conn, addr, target, hkcb, func(_ context.Context, authURL string) error {
			gotURL = authURL
			return nil
		})
		require.NoError(t, err)
		defer func() { _ = client.Close() }()

		require.Equal(t, "https://login.tailscale.com/a/check123", gotURL)
		require.NotNil(t, client.SSHClient())
		require.Equal(t, target, client.Target())

		sess, err := client.NewSession()
		require.NoError(t, err)
		defer func() { _ = sess.Close() }()

		stdin, stdout, err := sess.StartShell(80, 24, "xterm-ghostty")
		require.NoError(t, err)
		require.NotNil(t, stdin)
		require.NoError(t, sess.Resize(120, 40))

		buf := make([]byte, 64)
		n, err := stdout.Read(buf)
		require.NoError(t, err)
		require.Contains(t, string(buf[:n]), "hello-shell")
		require.NoError(t, stdin.Close())
		require.NoError(t, sess.Wait())
	})

	t.Run("passwordless banner check mode", func(t *testing.T) {
		srvCfg := &ssh.ServerConfig{
			NoClientAuth: true,
			NoClientAuthCallback: func(_ ssh.ConnMetadata) (*ssh.Permissions, error) {
				return &ssh.Permissions{}, nil
			},
			BannerCallback: func(_ ssh.ConnMetadata) string {
				return "# To authenticate, visit:\n#\thttps://login.tailscale.com/a/banner999\n"
			},
		}
		srvCfg.AddHostKey(hostSigner)

		conn, addr := startTestServer(t, srvCfg)
		target := Target{
			Addr:     netip.MustParseAddr("100.64.0.2"),
			HostKeys: []string{hostAuthKey},
			User:     "alice",
		}
		hkcb, err := HostKeyCallback(target.HostKeys)
		require.NoError(t, err)

		var gotURL string
		client, err := dialConn(t.Context(), conn, addr, target, hkcb, func(_ context.Context, authURL string) error {
			gotURL = authURL
			return nil
		})
		require.NoError(t, err)
		defer func() { _ = client.Close() }()
		require.Equal(t, "https://login.tailscale.com/a/banner999", gotURL)
	})

	t.Run("mismatched host key fails handshake", func(t *testing.T) {
		srvCfg := &ssh.ServerConfig{NoClientAuth: true}
		srvCfg.AddHostKey(otherSigner)

		conn, addr := startTestServer(t, srvCfg)
		target := Target{
			Addr:     netip.MustParseAddr("100.64.0.2"),
			HostKeys: []string{hostAuthKey},
			User:     "alice",
		}
		hkcb, err := HostKeyCallback(target.HostKeys)
		require.NoError(t, err)

		_, err = dialConn(t.Context(), conn, addr, target, hkcb, nil)
		require.Error(t, err)
		_ = otherAuthKey
	})

	t.Run("check mode handler error aborts handshake", func(t *testing.T) {
		srvCfg := &ssh.ServerConfig{
			KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
				_, err := client("", "https://login.tailscale.com/a/abort", nil, nil)
				return nil, err
			},
		}
		srvCfg.AddHostKey(hostSigner)

		conn, addr := startTestServer(t, srvCfg)
		target := Target{
			Addr:     netip.MustParseAddr("100.64.0.2"),
			HostKeys: []string{hostAuthKey},
			User:     "alice",
		}
		hkcb, err := HostKeyCallback(target.HostKeys)
		require.NoError(t, err)

		wantErr := errors.New("user canceled")
		_, err = dialConn(t.Context(), conn, addr, target, hkcb, func(_ context.Context, _ string) error {
			return wantErr
		})
		require.Error(t, err)
	})

	t.Run("server banner and keyboard-interactive messages preserved on rejection", func(t *testing.T) {
		srvCfg := &ssh.ServerConfig{
			BannerCallback: func(_ ssh.ConnMetadata) string {
				return "Access denied by policy\r\n"
			},
			KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
				_, _ = client(
					"Tailscale SSH",
					"Access denied by policy\n",
					[]string{"Contact your admin", "Contact your admin"},
					[]bool{false, false},
				)
				return nil, errors.New("rejected")
			},
		}
		srvCfg.AddHostKey(hostSigner)

		conn, addr := startTestServer(t, srvCfg)
		var msgMu sync.Mutex
		var gotMsgs []string
		target := Target{
			Addr:     netip.MustParseAddr("100.64.0.2"),
			HostKeys: []string{hostAuthKey},
			User:     "alice",
			OnServerMessage: func(msg string) {
				msgMu.Lock()
				gotMsgs = append(gotMsgs, msg)
				msgMu.Unlock()
			},
		}
		hkcb, err := HostKeyCallback(target.HostKeys)
		require.NoError(t, err)

		_, err = dialConn(t.Context(), conn, addr, target, hkcb, nil)
		require.Error(t, err)

		msgMu.Lock()
		msgs := append([]string(nil), gotMsgs...)
		msgMu.Unlock()
		require.Equal(t, []string{"Access denied by policy", "Contact your admin"}, msgs)

		wantServerMsg := "Access denied by policy\nContact your admin"
		require.Equal(t, wantServerMsg, ServerMessage(err))
		dialErr, ok := errors.AsType[*DialError](err)
		require.True(t, ok)
		require.Equal(t, wantServerMsg, dialErr.ServerMessage)
		require.Contains(t, dialErr.Error(), wantServerMsg)
		require.Error(t, dialErr.Unwrap())
	})

	t.Run("StartShell delivers remote stderr output", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })

		srvCfg := &ssh.ServerConfig{
			NoClientAuth: true,
			NoClientAuthCallback: func(_ ssh.ConnMetadata) (*ssh.Permissions, error) {
				return &ssh.Permissions{}, nil
			},
		}
		srvCfg.AddHostKey(hostSigner)

		go func() {
			sConn, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() { _ = sConn.Close() }()
			sshConn, chans, reqs, err := ssh.NewServerConn(sConn, srvCfg)
			if err != nil {
				return
			}
			defer func() { _ = sshConn.Close() }()
			go ssh.DiscardRequests(reqs)
			for newCh := range chans {
				if newCh.ChannelType() != "session" {
					_ = newCh.Reject(ssh.Prohibited, "unsupported channel")
					continue
				}
				ch, chReqs, err := newCh.Accept()
				if err != nil {
					continue
				}
				go func() {
					defer func() { _ = ch.Close() }()
					for req := range chReqs {
						switch req.Type {
						case "pty-req":
							if req.WantReply {
								_ = req.Reply(true, nil)
							}
						case "shell":
							if req.WantReply {
								_ = req.Reply(true, nil)
							}
							_, _ = ch.Write([]byte("stdout-line\r\n"))
							_, _ = ch.Stderr().Write([]byte("stderr-policy-error\r\n"))
							_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
							_ = ch.Close()
							return
						default:
							if req.WantReply {
								_ = req.Reply(false, nil)
							}
						}
					}
				}()
			}
		}()

		conn, err := net.Dial("tcp", ln.Addr().String())
		require.NoError(t, err)
		target := Target{
			Addr:     netip.MustParseAddr("100.64.0.2"),
			HostKeys: []string{hostAuthKey},
			User:     "alice",
		}
		hkcb, err := HostKeyCallback(target.HostKeys)
		require.NoError(t, err)

		client, err := dialConn(t.Context(), conn, ln.Addr().String(), target, hkcb, nil)
		require.NoError(t, err)
		defer func() { _ = client.Close() }()

		sess, err := client.NewSession()
		require.NoError(t, err)
		defer func() { _ = sess.Close() }()

		_, out, err := sess.StartShell(80, 24, "xterm-256color")
		require.NoError(t, err)

		allOut, err := io.ReadAll(out)
		require.NoError(t, err)
		require.Contains(t, string(allOut), "stdout-line")
		require.Contains(t, string(allOut), "stderr-policy-error")

		waitErr := sess.Wait()
		require.Error(t, waitErr)
	})
}
