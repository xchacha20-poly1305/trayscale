package tailssh

import (
	"errors"
	"fmt"
	"io"
	"sync"

	"golang.org/x/crypto/ssh"
)

const (
	defaultTerm = "xterm-256color"
	defaultCols = 80
	defaultRows = 24
)

// Session wraps an interactive SSH PTY shell session.
type Session struct {
	sess      *ssh.Session
	mu        sync.Mutex
	closed    bool
	outPipe   *io.PipeWriter
	closeOnce sync.Once
	closeErr  error
}

type syncPipeWriter struct {
	mu sync.Mutex
	pw *io.PipeWriter
}

func (w *syncPipeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pw.Write(p)
}

// StartShell allocates a PTY of the given dimensions and terminal type, starts
// the remote login shell, and returns its stdin writer and combined stdout/stderr reader.
func (s *Session) StartShell(cols, rows int, term string) (io.WriteCloser, io.Reader, error) {
	if s.sess == nil {
		return nil, nil, errors.New("tailssh: session is nil")
	}
	if term == "" {
		term = defaultTerm
	}
	if cols <= 0 {
		cols = defaultCols
	}
	if rows <= 0 {
		rows = defaultRows
	}

	stdin, err := s.sess.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("tailssh: stdin pipe: %w", err)
	}
	stdout, err := s.sess.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("tailssh: stdout pipe: %w", err)
	}
	stderr, err := s.sess.StderrPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("tailssh: stderr pipe: %w", err)
	}

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	// RequestPty expects height (rows) before width (cols).
	err = s.sess.RequestPty(term, rows, cols, modes)
	if err != nil {
		_ = s.Close()
		return nil, nil, fmt.Errorf("tailssh: request pty: %w", err)
	}
	err = s.sess.Shell()
	if err != nil {
		_ = s.Close()
		return nil, nil, fmt.Errorf("tailssh: start shell: %w", err)
	}

	pr, pw := io.Pipe()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = pw.Close()
		return stdin, pr, nil
	}
	s.outPipe = pw
	s.mu.Unlock()

	sw := &syncPipeWriter{pw: pw}
	var wg sync.WaitGroup
	copyStream := func(r io.Reader) {
		wg.Go(func() {
			_, _ = io.Copy(sw, r)
		})
	}
	copyStream(stdout)
	copyStream(stderr)
	go func() {
		wg.Wait()
		_ = pw.Close()
	}()

	return stdin, pr, nil
}

// Resize notifies the remote PTY of a terminal window size change.
func (s *Session) Resize(cols, rows int) error {
	if s.sess == nil {
		return errors.New("tailssh: session is nil")
	}
	if cols <= 0 || rows <= 0 {
		return nil
	}
	// WindowChange expects height (rows) before width (cols).
	if err := s.sess.WindowChange(rows, cols); err != nil {
		return fmt.Errorf("tailssh: window change: %w", err)
	}
	return nil
}

// Wait waits for the remote shell command to exit.
func (s *Session) Wait() error {
	if s.sess == nil {
		return errors.New("tailssh: session is nil")
	}
	return s.sess.Wait()
}

// Close closes the underlying SSH session.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		pw := s.outPipe
		s.outPipe = nil
		s.mu.Unlock()
		if pw != nil {
			_ = pw.Close()
		}
		if s.sess != nil {
			err := s.sess.Close()
			if err != nil && !errors.Is(err, io.EOF) {
				s.closeErr = err
			}
		}
	})
	return s.closeErr
}
