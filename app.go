// Package main is the Wails desktop app: a thin wrapper around
// internal/app, which holds the login, chat list, history and send logic.
package main

import (
	"context"

	"github.com/S-daemon/evx/internal/app"
)

// App struct
type App struct {
	ctx  context.Context
	core *app.App
}

// NewApp creates a new App application struct
func NewApp() *App {
	return &App{core: app.New("")}
}

// startup is called when the app starts. The context is saved
// so we can call the runtime methods
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
}

// Login logs in from a cookies.txt file and connects the tunnel.
func (a *App) Login(cookieFile string) (map[string]any, error) {
	return a.core.Login(cookieFile)
}

// Status reports whether a saved login still works, connecting if needed.
func (a *App) Status() (map[string]any, error) {
	return a.core.Status()
}

// ListSessions returns the chats: main first, then pinned, then newest.
func (a *App) ListSessions() ([]app.SessionItem, error) {
	return a.core.ListSessions()
}

// GetHistory returns the newest history events for a chat, oldest first.
// An empty sessionID means the main chat.
func (a *App) GetHistory(sessionID string, limit int) ([]app.HistoryEvent, error) {
	return a.core.GetHistory(sessionID, limit)
}

// Send opens chat.stream and returns at once; the reply arrives through
// the history poll.
func (a *App) Send(text, sessionID string) error {
	return a.core.Send(text, sessionID)
}

// DownloadFile fetches a sandbox file's bytes and returns them
// base64-encoded for the frontend.
func (a *App) DownloadFile(path string) (string, error) {
	return a.core.DownloadFile(path)
}

// NewChat starts a side chat and returns its session id.
func (a *App) NewChat(title string) (string, error) {
	return a.core.NewChat(title)
}

// Rename renames a side chat.
func (a *App) Rename(sessionID string, title string) error {
	return a.core.Rename(sessionID, title)
}
