// Command evx: the Go client for Muse.
//
//	login [--cookie-file PATH] [--vm-id ID]
//	status [--cookie-file PATH]
//	send TEXT [--session-id ID] [--wait SEC]
//	sessions
//	version
//
// Output is JSON on stdout, like the Python client. Tokens and cookies are
// never printed.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/S-daemon/evx/internal/config"
	"github.com/S-daemon/evx/internal/cookies"
	"github.com/S-daemon/evx/internal/gateway"
	"github.com/S-daemon/evx/internal/login"
)

const version = "0.2.7"

func out(v any) {
	raw, _ := json.Marshal(v)
	fmt.Println(string(raw))
}

func fail(code int, msg string) {
	out(map[string]any{"ok": false, "error": msg})
	os.Exit(code)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version":
		fmt.Println("evx " + version)
	case "login":
		cmdLogin(os.Args[2:])
	case "status":
		cmdStatus(os.Args[2:])
	case "send":
		cmdSend(os.Args[2:])
	case "sessions":
		cmdSessions(os.Args[2:])
	case "doctor":
		cmdDoctor(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: evx <login|status|send|sessions|doctor|version> [options]")
}

func loginSession(cookieFile, vmID string) *login.LoginSession {
	if cookieFile != "" {
		sess, err := login.LoginFromFile(cookieFile, vmID)
		if err != nil {
			fail(2, err.Error())
		}
		return sess
	}
	sess, _, _, err := login.LoginFromCookieFiles(vmID)
	if err != nil {
		fail(2, err.Error())
	}
	return sess
}

func cmdLogin(args []string) {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	cookieFile := fs.String("cookie-file", "", "cookies.txt to log in with")
	vmID := fs.String("vm-id", "", "VM id (skip the session lookup)")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	sess := loginSession(*cookieFile, *vmID)
	out(map[string]any{"ok": true, "vm_id": sess.VMID})
}

func cmdStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	cookieFile := fs.String("cookie-file", "", "cookies.txt to check")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	var header string
	if *cookieFile != "" {
		h, err := cookies.LoadCookies(*cookieFile)
		if err != nil {
			fail(2, err.Error())
		}
		header = h
	} else {
		files := cookies.FindCookieFiles()
		if len(files) == 0 {
			fail(2, "no cookies (run `evx login` first)")
		}
		h, err := cookies.LoadCookies(files[0])
		if err != nil {
			fail(2, err.Error())
		}
		header = h
	}
	st, err := login.Status(header)
	if err != nil {
		fail(2, err.Error())
	}
	out(st)
}

func cmdSend(args []string) {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	sessionID := fs.String("session-id", "", "chat to send to (default: main chat)")
	wait := fs.Int("wait", 300, "seconds to wait for replies")
	cookieFile := fs.String("cookie-file", "", "cookies.txt to log in with")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fail(2, "send needs a message")
	}
	sess := loginSession(*cookieFile, "")
	gw, err := gateway.New(sess.VMID, sess.HatchToken, "")
	if err != nil {
		fail(3, err.Error())
	}
	defer gw.Close()
	replies, err := gw.SendMessage(rest[0], *sessionID,
		time.Duration(*wait)*time.Second, time.Second, 10*time.Second,
		func(r gateway.Reply) {
			out(map[string]any{"ok": true, "seq": r.Seq, "text": r.Text})
		})
	if err != nil {
		fail(3, err.Error())
	}
	if len(replies) == 0 {
		fail(4, "no reply within the wait time")
	}
}

func cmdSessions(args []string) {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	cookieFile := fs.String("cookie-file", "", "cookies.txt to log in with")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	sess := loginSession(*cookieFile, "")
	gw, err := gateway.New(sess.VMID, sess.HatchToken, "")
	if err != nil {
		fail(3, err.Error())
	}
	defer gw.Close()
	res, err := gw.Sessions()
	if err != nil {
		fail(3, err.Error())
	}
	out(res)
}

func cmdDoctor(args []string) {
	_ = args
	checks := []map[string]any{}
	files := cookies.FindCookieFiles()
	if len(files) == 0 {
		checks = append(checks, map[string]any{
			"name": "cookies", "ok": false,
			"fix": "export muse.ai cookies to ~/.config/evx/cookies.txt (evx export-cookies, or a browser extension)",
		})
	} else {
		checks = append(checks, map[string]any{
			"name": "cookies", "ok": true,
			"detail": fmt.Sprintf("%d file(s), newest %s", len(files), files[0]),
		})
	}
	checks = append(checks, map[string]any{
		"name": "config", "ok": true,
		"detail": fmt.Sprintf("dir %s, node_id %s", config.Dir(), config.NodeID()),
	})
	out(map[string]any{"ok": true, "checks": checks})
}
