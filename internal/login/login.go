// Package login turns browser cookies into a tunnel session:
//
//  1. POST /api/auth/check with the cookies            -> access_token
//  2. GET  /api/session      with the cookies            -> vm_id
//  3. POST /api/hatch/token  with cookies + Bearer token -> hatch token
//
// Tokens are secrets just like cookies: they live in memory and are never
// printed. Requests go through a Chrome-impersonating TLS client because
// muse.ai requires Sec-Fetch-* headers and rejects odd TLS fingerprints.
package login

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"

	"github.com/S-daemon/evx/internal/cookies"
)

const ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/153.0.0.0 Safari/537.36"

// AuthError is a login failure (bad/expired cookies, unexpected response).
type AuthError struct{ msg string }

func (e *AuthError) Error() string { return e.msg }

// VMUnavailable means the VM is restarting: not a login error, just wait.
type VMUnavailable struct{ msg string }

func (e *VMUnavailable) Error() string { return e.msg }

// LoginSession is a session ready to open the tunnel to the VM.
// No secrets in its String form.
type LoginSession struct {
	VMID        string
	AccessToken string
	HatchToken  string
}

func (s *LoginSession) String() string {
	return fmt.Sprintf("LoginSession(vm_id=%q, tokens=<hidden>)", s.VMID)
}

// WSURL is the tunnel URL for this session.
func (s *LoginSession) WSURL() string {
	return "wss://hatch.metaaivm.com/v1/noise?vm_id=" + s.VMID +
		"&auth_token=" + s.HatchToken
}

func newClient() (tls_client.HttpClient, error) {
	return tls_client.NewHttpClient(
		tls_client.NewNoopLogger(),
		tls_client.WithTimeoutSeconds(20),
		tls_client.WithClientProfile(profiles.Chrome_152),
	)
}

func headers(cookiesHeader, accessToken string) fhttp.Header {
	h := fhttp.Header{}
	h.Set("User-Agent", ua)
	h.Set("Referer", "https://muse.ai/")
	h.Set("Origin", "https://muse.ai")
	h.Set("Sec-Fetch-Site", "same-origin")
	h.Set("Sec-Fetch-Mode", "cors")
	h.Set("Sec-Fetch-Dest", "empty")
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("Cookie", cookiesHeader)
	if accessToken != "" {
		h.Set("Authorization", "Bearer "+accessToken)
	}
	return h
}

func doJSON(client tls_client.HttpClient, method, url string, header fhttp.Header, body []byte) (int, []byte, fhttp.Header, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := fhttp.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header = header
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, raw, resp.Header, nil
}

// AuthCheck posts /api/auth/check and returns the access token plus any
// Set-Cookie values (the server may rotate the session there).
func AuthCheck(cookiesHeader string) (string, []string, error) {
	client, err := newClient()
	if err != nil {
		return "", nil, err
	}
	status, raw, header, err := doJSON(client, "POST", "https://muse.ai/api/auth/check",
		headers(cookiesHeader, ""), []byte{})
	if err != nil {
		return "", nil, err
	}
	if status != 200 {
		return "", nil, &AuthError{fmt.Sprintf("auth/check -> %d (cookies expired? export them again)", status)}
	}
	var d struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &d); err != nil || d.AccessToken == "" {
		return "", nil, &AuthError{"auth/check returned something unexpected"}
	}
	return d.AccessToken, header["Set-Cookie"], nil
}

// FetchSessionInfo gets /api/session: info about the assigned personal VM.
func FetchSessionInfo(cookiesHeader string) (map[string]any, error) {
	client, err := newClient()
	if err != nil {
		return nil, err
	}
	status, raw, _, err := doJSON(client, "GET", "https://muse.ai/api/session",
		headers(cookiesHeader, ""), nil)
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, &AuthError{fmt.Sprintf("api/session -> %d (cookies expired? export them again)", status)}
	}
	var info map[string]any
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, &AuthError{"api/session returned non-JSON"}
	}
	if _, ok := info["vm_id"]; !ok {
		return nil, &VMUnavailable{fmt.Sprintf("VM unavailable (%v); retry shortly", info)}
	}
	return info, nil
}

// FetchHatchToken posts /api/hatch/token for the WebSocket tunnel token.
func FetchHatchToken(cookiesHeader, accessToken, vmID string) (string, error) {
	client, err := newClient()
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]string{
		"vmAddress": "wss://" + vmID + ".metaaivm.com/",
		"vmName":    vmID,
	})
	status, raw, _, err := doJSON(client, "POST", "https://muse.ai/api/hatch/token",
		headers(cookiesHeader, accessToken), body)
	if err != nil {
		return "", err
	}
	if status != 200 {
		return "", &AuthError{fmt.Sprintf("hatch/token -> %d", status)}
	}
	var d struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &d); err != nil || d.Token == "" {
		return "", &AuthError{"hatch/token returned something unexpected"}
	}
	return d.Token, nil
}

// Login runs the full flow. cookiesHeader is the `a=b; c=d` header.
// CR/LF are stripped: a header value carrying one makes the HTTP
// client refuse the request, and Windows-written cookies files are
// full of them.
func Login(cookiesHeader, vmID string) (*LoginSession, error) {
	cookiesHeader = strings.NewReplacer("\r", "", "\n", "").Replace(cookiesHeader)
	if cookiesHeader == "" || !strings.Contains(cookiesHeader, "hatch_sess=") {
		return nil, &AuthError{"missing cookies (no hatch_sess, no login)"}
	}
	accessToken, _, err := AuthCheck(cookiesHeader)
	if err != nil {
		return nil, err
	}
	if vmID == "" {
		info, err := FetchSessionInfo(cookiesHeader)
		if err != nil {
			return nil, err
		}
		vmID, _ = info["vm_id"].(string)
	}
	hatchToken, err := FetchHatchToken(cookiesHeader, accessToken, vmID)
	if err != nil {
		return nil, err
	}
	return &LoginSession{VMID: vmID, AccessToken: accessToken, HatchToken: hatchToken}, nil
}

// LoginFromFile logs in reading a cookies.txt file.
func LoginFromFile(path, vmID string) (*LoginSession, error) {
	header, err := cookies.LoadCookies(path)
	if err != nil {
		return nil, err
	}
	return Login(header, vmID)
}

// LoginFromCookieFiles logs in from the exported cookies files, newest first.
// It returns the session, the header used, and the origin. VMUnavailable
// propagates: the VM being down is not a cookie problem.
func LoginFromCookieFiles(vmID string) (*LoginSession, string, string, error) {
	files := cookies.FindCookieFiles()
	if len(files) == 0 {
		return nil, "", "", &AuthError{"no exported cookies files found (run `evx export-cookies --browser all` first)"}
	}
	var errs []string
	for _, path := range files {
		header, err := cookies.LoadCookies(path)
		if err != nil {
			errs = append(errs, path+": "+err.Error())
			continue
		}
		sess, err := Login(header, vmID)
		if err != nil {
			if _, ok := err.(*VMUnavailable); ok {
				return nil, "", "", err
			}
			errs = append(errs, path+": "+err.Error())
			continue
		}
		return sess, header, "file " + path, nil
	}
	return nil, "", "", &AuthError{"no working session in the exported cookies files (" + strings.Join(errs, "; ") + ")"}
}

// Status is a lightweight check: whether the cookies are still alive and
// which VM they map to.
func Status(cookiesHeader string) (map[string]any, error) {
	accessToken, _, err := AuthCheck(cookiesHeader)
	if err != nil {
		return nil, err
	}
	info, err := FetchSessionInfo(cookiesHeader)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":                    true,
		"vm_id":                 info["vm_id"],
		"access_token_obtained": accessToken != "",
	}, nil
}
