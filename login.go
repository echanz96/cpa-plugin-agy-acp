package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// loginSession tracks one in-flight `agy acp --login` subprocess so the admin
// page can show the Google auth link, then feed back the pasted code.
type loginSession struct {
	Name     string
	Dir      string
	Link     string
	State    string // pending | running | done | failed | waiting-code
	Error    string
	Started  time.Time
	stdin    io.WriteCloser
	proc     *loginProc
	outBuf   strings.Builder
	mu       sync.Mutex
	linkRe   *regexp.Regexp
	doneFlag bool
}

type loginProc struct {
	cmd    *acpCmd
	killed bool
}

var (
	loginMu    sync.Mutex
	logins     = map[string]*loginSession{}
	authLinkRE = regexp.MustCompile(`https://accounts\.google\.com/\S+`)
)

func validAccountName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	if name == defaultAccount {
		return true // the default account can be re-logged-in, just not deleted
	}
	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func accountDir(name string) string {
	if name == defaultAccount {
		return filepath.Join(os.Getenv("HOME"), ".gemini")
	}
	return filepath.Join(agyHome(), name, ".gemini")
}

// startLogin launches `agy acp --login` for an account and captures the auth
// link. It works for both new accounts and re-binding an existing account
// (including the default one) to a different Google account.
func startLogin(name string) (*loginSession, error) {
	if !validAccountName(name) {
		return nil, fmt.Errorf("invalid account name %q (use letters, digits, - or _)", name)
	}
	dir := accountDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	loginMu.Lock()
	if old, ok := logins[name]; ok && old.State != "done" && old.State != "failed" {
		old.close()
	}
	s := &loginSession{Name: name, Dir: dir, State: "pending", Started: time.Now(), linkRe: authLinkRE}
	logins[name] = s
	loginMu.Unlock()

	p, err := startLoginProc(name, dir)
	if err != nil {
		s.fail(err.Error())
		return s, err
	}
	s.proc = &loginProc{cmd: p.cmd}
	s.stdin = p.stdin
	go s.pump(p.stdout)
	return s.snapshot(), nil
}

// pump reads subprocess output line by line, extracts the auth link from a
// complete line (so it is never truncated mid-URL), and waits for exit.
func (s *loginSession) pump(stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 1<<16)
	gotLink := false
	for {
		line, err := r.ReadString('\n')
		if line != "" && !gotLink {
			if m := s.linkRe.FindString(line); m != "" {
				s.mu.Lock()
				s.Link = trimTrailingPunct(m)
				s.State = "waiting-code"
				s.mu.Unlock()
				gotLink = true
			}
		}
		if err != nil {
			// Flush any trailing partial line (no newline before EOF).
			if line != "" && !gotLink {
				if m := s.linkRe.FindString(line); m != "" {
					s.mu.Lock()
					s.Link = trimTrailingPunct(m)
					s.State = "waiting-code"
					s.mu.Unlock()
					gotLink = true
				}
			}
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.doneFlag {
		return
	}
	// Process exited. Login succeeded only if a token got written.
	if email, ok := tokenEmail(s.Dir); ok && email != "" {
		s.State = "done"
		s.Error = ""
		recordResult(s.Name, true, "")
	} else {
		s.State = "failed"
		if s.Error == "" {
			s.Error = "login did not complete (no token written)"
		}
	}
}

func trimTrailingPunct(u string) string {
	return strings.TrimRight(u, ".,;)]}>\"'")
}

// submitCode feeds the pasted authorization code into the running process.
func (s *loginSession) submitCode(code string) error {
	s.mu.Lock()
	proc := s.proc
	s.mu.Unlock()
	if proc == nil || proc.killed {
		return fmt.Errorf("login process is not running")
	}
	if s.stdin == nil {
		return fmt.Errorf("login stdin unavailable")
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return fmt.Errorf("empty code")
	}
	if _, err := io.WriteString(s.stdin, code+"\n"); err != nil {
		return err
	}
	s.mu.Lock()
	s.State = "running"
	s.mu.Unlock()
	return nil
}

func (s *loginSession) snapshot() *loginSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &loginSession{
		Name:    s.Name,
		Dir:     s.Dir,
		Link:    s.Link,
		State:   s.State,
		Error:   s.Error,
		Started: s.Started,
	}
}

func (s *loginSession) fail(msg string) {
	s.mu.Lock()
	s.State = "failed"
	s.Error = msg
	s.doneFlag = true
	s.mu.Unlock()
}

func (s *loginSession) close() {
	s.mu.Lock()
	s.doneFlag = true
	s.mu.Unlock()
	if s.proc != nil {
		s.proc.cmd.kill()
		s.proc.killed = true
	}
}

func getLogin(name string) *loginSession {
	loginMu.Lock()
	defer loginMu.Unlock()
	return logins[name]
}

func loginSnapshot(name string) *loginSession {
	if s := getLogin(name); s != nil {
		return s.snapshot()
	}
	return nil
}

func cancelLogin(name string) {
	if s := getLogin(name); s != nil {
		s.close()
	}
}

// deleteAccount removes an account's directory (default is protected).
func deleteAccount(name string) error {
	if name == defaultAccount {
		return fmt.Errorf("cannot delete the default account (~/.gemini)")
	}
	if !validAccountName(name) {
		return fmt.Errorf("invalid account name")
	}
	if email, ok := tokenEmail(accountDir(name)); ok && email != "" {
		// proceed; caller confirmed
	}
	cancelLogin(name)
	if err := os.RemoveAll(filepath.Join(agyHome(), name)); err != nil {
		return err
	}
	// drop persisted state
	st := loadState()
	stateMu.Lock()
	delete(st.Accounts, name)
	_ = saveState(st)
	stateMu.Unlock()
	return nil
}
