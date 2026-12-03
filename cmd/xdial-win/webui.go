//go:build windows

package main

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

//go:embed web/index.html
var dashboardHTML []byte

type DashboardServer struct {
	ctrl     *AppController
	token    string
	listener net.Listener
	server   *http.Server
	onQuit   func()
}

func StartDashboardServer(ctrl *AppController, onQuit func()) (*DashboardServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen dashboard server: %w", err)
	}
	ds := &DashboardServer{
		ctrl:     ctrl,
		token:    randomHex(24),
		listener: ln,
		onQuit:   onQuit,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", ds.handleIndex)
	mux.HandleFunc("/api/status", ds.withAuth(ds.handleStatus))
	mux.HandleFunc("/api/connect", ds.withAuth(ds.handleConnect))
	mux.HandleFunc("/api/disconnect", ds.withAuth(ds.handleDisconnect))
	mux.HandleFunc("/api/scenario", ds.withAuth(ds.handleScenario))
	mux.HandleFunc("/api/sysproxy", ds.withAuth(ds.handleSysProxy))
	mux.HandleFunc("/api/tun", ds.withAuth(ds.handleTUN))
	mux.HandleFunc("/api/settings", ds.withAuth(ds.handleSettings))
	mux.HandleFunc("/api/profile", ds.withAuth(ds.handleProfile))
	mux.HandleFunc("/api/profile/template", ds.withAuth(ds.handleProfileTemplate))
	mux.HandleFunc("/api/vpn/save", ds.withAuth(ds.handleVPNSave))
	mux.HandleFunc("/api/vpn/login", ds.withAuth(ds.handleVPNLogin))
	mux.HandleFunc("/api/vpn/forget", ds.withAuth(ds.handleVPNForget))
	mux.HandleFunc("/api/vpn/delete", ds.withAuth(ds.handleVPNDelete))
	mux.HandleFunc("/api/import/json", ds.withAuth(ds.handleImportJSON))
	mux.HandleFunc("/api/import/subscription", ds.withAuth(ds.handleImportSubscription))
	mux.HandleFunc("/api/test", ds.withAuth(ds.handleTest))
	mux.HandleFunc("/api/logs", ds.withAuth(ds.handleLogs))
	mux.HandleFunc("/api/quit", ds.withAuth(ds.handleQuit))

	ds.server = &http.Server{Handler: mux}
	go func() {
		_ = ds.server.Serve(ln)
	}()
	return ds, nil
}

func (ds *DashboardServer) URL() string {
	return fmt.Sprintf("http://%s/?token=%s", ds.listener.Addr().String(), ds.token)
}

func (ds *DashboardServer) Close() {
	if ds.server != nil {
		_ = ds.server.Close()
	}
}

func (ds *DashboardServer) checkToken(r *http.Request) bool {
	got := r.Header.Get("X-XDial-Token")
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	if got == "" {
		if c, err := r.Cookie("xdial_token"); err == nil {
			got = c.Value
		}
	}
	return len(got) == len(ds.token) && subtle.ConstantTimeCompare([]byte(got), []byte(ds.token)) == 1
}

func (ds *DashboardServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !ds.checkToken(r) {
		http.Error(w, "Unauthorized: please open XDial Dashboard from the Windows system tray icon.", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "xdial_token",
		Value:    ds.token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(dashboardHTML)
}

func (ds *DashboardServer) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !ds.checkToken(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

func (ds *DashboardServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": ds.ctrl.Status(),
	})
}

func (ds *DashboardServer) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	if err := ds.ctrl.Connect(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	if err := ds.ctrl.Disconnect(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleScenario(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 64*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.SelectScenario(body.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleSysProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 16*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.SetSystemProxy(body.Enabled); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleTUN(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 16*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	relaunching, err := ds.ctrl.SetTUNMode(body.Enabled)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "relaunching": relaunching, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		ListenPort      int  `json:"listen_port"`
		AutoSystemProxy bool `json:"auto_system_proxy"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 16*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.UpdateSettings(body.ListenPort, body.AutoSystemProxy); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleProfile(w http.ResponseWriter, r *http.Request) {
	raw, err := ds.ctrl.RawProfileJSON()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"profile": string(raw),
	})
}

func (ds *DashboardServer) handleProfileTemplate(w http.ResponseWriter, r *http.Request) {
	raw, err := ds.ctrl.ShareTemplateJSON()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="default-profile.json"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (ds *DashboardServer) handleVPNSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var req SaveVPNRequest
	if err := decodeLimitedJSON(r.Body, &req, 512*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.SaveVPNLine(req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleVPNLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var req VPNLoginRequest
	if err := decodeLimitedJSON(r.Body, &req, 64*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.LoginAndConnectVPN(req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleVPNForget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 64*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.ForgetVPNCredentials(body.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleVPNDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 64*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.DeleteVPNLine(body.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": ds.ctrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleImportJSON(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 8*1024*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.ImportProfileJSON([]byte(body.Content), strings.TrimSpace(body.Name)); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleImportSubscription(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		Name    string `json:"name"`
		URL     string `json:"url"`
		Content string `json:"content"`
		Format  string `json:"format"`
	}
	if err := decodeLimitedJSON(r.Body, &body, 8*1024*1024); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ds.ctrl.ImportSubscription(body.URL, body.Content, body.Format, strings.TrimSpace(body.Name)); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ds.ctrl.Status()})
}

func (ds *DashboardServer) handleTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	_ = decodeLimitedJSON(r.Body, &body, 16*1024)
	code, ms, err := ds.ctrl.TestProxyConnectivity(body.URL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "http_status": code, "latency_ms": ms})
}

func (ds *DashboardServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "logs": ds.ctrl.Logs()})
}

func (ds *DashboardServer) handleQuit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if ds.onQuit != nil {
		go ds.onQuit()
	}
}

func decodeLimitedJSON(r io.Reader, dst any, maxBytes int64) error {
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
