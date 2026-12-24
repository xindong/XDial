package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Update checks run on the tray timer. Network work runs in one goroutine
// at a time and hands its result back through updates.done.
var updates struct {
	updateState
	running  bool
	next     time.Time
	notified int // the build already announced in this session
	balloon  bool
	done     chan updateResult
	percent  atomic.Int32
}

type updateResult struct {
	install  bool
	download bool
	release  updateRelease
	path     string
	newer    bool
	closed   bool
	err      error
}

var errUpdateClosed = errors.New("update feed closed")

func updateSupportNow() updateSupport {
	if _, ok := updateFeed(); !ok {
		return updateManual
	}
	if !installedHome() {
		return updatePortable
	}
	if _, ok := runningSigner(); !ok {
		return updateUnsigned
	}
	return updateAvailable
}

func updateFeed() (*url.URL, bool) {
	if employeeProfile == "" || previewOnly() {
		return nil, false
	}
	if _, ok := runningVersion(); !ok {
		return nil, false
	}
	return feedBase(updateBase)
}

func currentUpdateRow() generalRow {
	st := updates.updateState
	if st.stage == updateFetching {
		st.percent = int(updates.percent.Load())
	}
	return updateRow(st, updateSupportNow())
}

// pollUpdates applies finished work and starts the next due check.
func pollUpdates() {
	select {
	case r := <-updates.done:
		updates.running = false
		finishUpdate(r)
	default:
	}
	if updates.stage == updateFetching {
		refreshAbout()
	}
	now := time.Now()
	if updates.next.IsZero() {
		updates.next = now.Add(updateFirstCheck)
	}
	if updates.running || now.Before(updates.next) || tray.quitting {
		return
	}
	if s := updateSupportNow(); s == updateManual || s == updatePortable {
		updates.next = now.Add(updateEvery)
		return
	}
	if updates.stage == updateReady || updates.stage == updateFetching || updates.stage == updateInstalling {
		updates.next = now.Add(updateEvery)
		return
	}
	startUpdateCheck()
}

func startUpdateCheck() {
	base, ok := updateFeed()
	if !ok || updates.running {
		return
	}
	v, _ := runningVersion()
	updates.running = true
	if updates.stage != updateFound {
		updates.stage = updateChecking
	}
	if updates.done == nil {
		updates.done = make(chan updateResult, 1)
	}
	refreshAbout()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		rel, err := fetchUpdate(ctx, base)
		updates.done <- updateResult{release: rel, newer: err == nil && rel.newerThan(v), closed: errors.Is(err, errUpdateClosed), err: err}
	}()
}

func startUpdateDownload(rel updateRelease) {
	if updates.running {
		return
	}
	dir, err := updateDir()
	if err != nil {
		showError(errors.New("无法保存更新文件。"))
		return
	}
	updates.running = true
	updates.stage, updates.release = updateFetching, rel
	updates.percent.Store(0)
	refreshAbout()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		path, err := downloadUpdate(ctx, dir, rel, &updates.percent)
		updates.done <- updateResult{download: true, release: rel, path: path, err: err}
	}()
}

func finishUpdate(r updateResult) {
	now := time.Now()
	switch {
	case r.install:
		// A successful upgrade closes this tray. If still here, cancellation
		// or an early failure must allow an explicit retry, never a loop.
		updates.stage = updateReady
		if r.err != nil {
			var e *exec.ExitError
			if !errors.As(r.err, &e) {
				showError(errors.New(tr("无法启动更新程序。", "Could not start the updater.")))
			} else if e.ExitCode() == updateInvalid {
				updates.stage, updates.path = updateFound, ""
				showError(errors.New(tr("更新文件未通过校验，请重新下载。", "Verification failed. Download the update again.")))
			} else if e.ExitCode() != updateReported {
				showError(errors.New(tr("未能完成更新，请重试。", "Update did not complete. Please try again.")))
			}
		}
	case r.download && r.err == nil:
		updates.stage, updates.path = updateReady, r.path
		if !tray.quitting {
			installUpdate()
		}
	case r.download:
		updates.stage = updateFound
		showError(errors.New(tr("下载或校验失败，请稍后重试。", "Download or verification failed. Try again later.")))
	case r.closed:
		updates.stage, updates.next = updateClosed, now.Add(updateRetry)
	case r.err != nil:
		updates.stage, updates.next = updateFailed, now.Add(updateRetry)
	case r.newer:
		updates.checked, updates.next = now, now.Add(updateEvery)
		if updates.stage != updateReady || updates.release.version.build != r.release.version.build {
			updates.stage, updates.release, updates.path = updateFound, r.release, ""
		}
		if updates.notified != r.release.version.build {
			updates.notified = r.release.version.build
			notifyUser(true, "XDial 有新版本", tr("新版本 "+r.release.version.label()+" 可用。点按查看。", "Version "+r.release.version.label()+" is available. Click to view."))
			updates.balloon = true
		}
	default:
		updates.stage, updates.checked, updates.next = updateLatest, now, now.Add(updateEvery)
	}
	refreshAbout()
}

// updateBalloonClicked opens 关于与更新 after the update notification.
func updateBalloonClicked() bool {
	if !updates.balloon {
		return false
	}
	updates.balloon = false
	if s := settingsWindow; s != nil {
		// Route through the same handler as the About button. Don't switch
		// out from under an open modal editor or diagnostic dialog.
		if !s.busy && s.hwnd != 0 && dialogTarget(s.hwnd) == s.hwnd {
			s.run(prefsAbout)
		}
		foregroundDialog(s.hwnd)
	} else {
		settingsStartGeneral = generalAbout
		showSettings() // modal; an early return must not leave the page pending
		settingsStartGeneral = generalNone
	}
	return true
}

func refreshAbout() {
	if s := settingsWindow; s != nil && s.general == generalAbout && !tray.quitting {
		s.refresh()
	}
}

// updateAct runs one click on the update row.
func updateAct() {
	if updates.running || tray.quitting {
		return
	}
	switch updates.stage {
	case updateChecking, updateFetching, updateInstalling:
	case updateFound:
		if updateSupportNow() == updateAvailable {
			startUpdateDownload(updates.release)
		}
	case updateReady:
		installUpdate()
	default:
		startUpdateCheck()
	}
}

func installUpdate() {
	if updates.running || updateSupportNow() != updateAvailable {
		return
	}
	updates.running, updates.stage = true, updateInstalling
	refreshAbout()
	rel, path := updates.release, updates.path
	go func() {
		err := runUpdateHelper(path, rel)
		updates.done <- updateResult{install: true, err: err}
	}()
}

// The installer closes every process using the installed image. Run a copy
// with the desktop user's token so it can wait for setup and reopen the tray.
func runUpdateHelper(path string, rel updateRelease) error {
	image, ok := installedImage()
	if !ok || !installedHome() {
		return errLease
	}
	src, err := os.Open(image)
	if err != nil {
		return err
	}
	defer src.Close()
	f, err := os.CreateTemp(filepath.Dir(path), "restart-*.exe")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, src)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// Do not hold the installed executable open through the replacement.
	src.Close()
	lock, err := lockUpdateFile(f.Name())
	if err != nil {
		return err
	}
	defer windows.CloseHandle(lock)
	a, err := authenticodeFingerprint(image)
	if err != nil {
		return err
	}
	b, err := authenticodeFingerprint(f.Name())
	if err != nil || !bytes.Equal(a, b) {
		return errLease
	}
	args := []string{"-apply-update", rel.version.name, strconv.Itoa(rel.version.build), rel.revision, strconv.FormatInt(rel.size, 10), rel.sha256}
	if rel.version.display != "" {
		args = append(args, rel.version.display)
	}
	cmd := exec.Command(f.Name(), args...)
	return cmd.Run()
}

func updateClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableCompression: true, MaxResponseHeaderBytes: 16384, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 20 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// openUpdate treats a refusal, a redirect or an HTML page like Android: the
// feed is not open to this client yet.
func openUpdate(ctx context.Context, target string, limit int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := updateClient().Do(req)
	if err != nil {
		return nil, err
	}
	html := strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html")
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404 || (resp.StatusCode >= 300 && resp.StatusCode < 400) || (resp.StatusCode == 200 && html):
		resp.Body.Close()
		return nil, errUpdateClosed
	case resp.StatusCode != 200 || resp.ContentLength > limit:
		resp.Body.Close()
		return nil, errors.New("invalid update response")
	}
	return resp, nil
}

func fetchUpdate(ctx context.Context, b *url.URL) (updateRelease, error) {
	resp, err := openUpdate(ctx, b.JoinPath("latest.json").String(), maxUpdateManifest)
	if err != nil {
		return updateRelease{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateManifest+1))
	if err != nil {
		return updateRelease{}, err
	}
	return parseUpdateManifest(b, body, runtime.GOARCH)
}

func updateDir() (string, error) {
	dir, err := editionDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "updates")
	return dir, os.MkdirAll(dir, 0o700)
}

// downloadUpdate keeps only a verified installer. Older downloads go.
func downloadUpdate(ctx context.Context, dir string, rel updateRelease, percent *atomic.Int32) (string, error) {
	resp, err := openUpdate(ctx, rel.url.String(), rel.size)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	f, err := os.CreateTemp(dir, "download-*.part")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	keep := false
	defer func() {
		if !keep {
			os.Remove(tmp)
		}
	}()
	h := sha256.New()
	var n int64
	buf := make([]byte, 64<<10)
	for {
		k, rerr := resp.Body.Read(buf)
		if k > 0 {
			n += int64(k)
			if n > rel.size {
				f.Close()
				return "", errors.New("oversize update")
			}
			h.Write(buf[:k])
			if _, werr := f.Write(buf[:k]); werr != nil {
				f.Close()
				return "", werr
			}
			percent.Store(int32(n * 100 / rel.size))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return "", rerr
		}
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if n != rel.size || hex.EncodeToString(h.Sum(nil)) != rel.sha256 {
		return "", errors.New("update hash mismatch")
	}
	path := filepath.Join(dir, rel.fileName())
	os.Remove(path)
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	if err := verifyInstaller(path, rel); err != nil {
		os.Remove(path)
		return "", err
	}
	keep = true
	return path, nil
}

// verifyInstaller checks the size and hash from the manifest, a valid
// Authenticode signature and the same signer as the running program.
func verifyInstaller(path string, rel updateRelease) error {
	data, err := os.ReadFile(path)
	if err != nil || int64(len(data)) != rel.size {
		return errors.New("update size mismatch")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != rel.sha256 {
		return errors.New("update hash mismatch")
	}
	want, ok := runningSigner()
	if !ok {
		return errors.New("running program is unsigned")
	}
	got, err := authenticodeFingerprint(path)
	if err != nil || !bytes.Equal(got, want) {
		return errors.New("update signer mismatch")
	}
	return nil
}

var runningSignerCache struct {
	done        bool
	fingerprint []byte
}

func runningSigner() ([]byte, bool) {
	if !runningSignerCache.done {
		runningSignerCache.done = true
		if exe, err := os.Executable(); err == nil {
			runningSignerCache.fingerprint, _ = authenticodeFingerprint(exe)
		}
	}
	return runningSignerCache.fingerprint, len(runningSignerCache.fingerprint) > 0
}

var (
	wintrust                  = windows.NewLazySystemDLL("wintrust.dll")
	procProvDataFromStateData = wintrust.NewProc("WTHelperProvDataFromStateData")
	procProvSignerFromChain   = wintrust.NewProc("WTHelperGetProvSignerFromChain")
)

// The leading fields of CRYPT_PROVIDER_SGNR and CRYPT_PROVIDER_CERT.
type cryptProviderSigner struct {
	Size       uint32
	VerifyAsOf windows.Filetime
	CertCount  uint32
	CertChain  *cryptProviderCert
}

type cryptProviderCert struct {
	Size uint32
	Cert *windows.CertContext
}

// authenticodeFingerprint returns the SHA-256 fingerprint of the leaf certificate of
// a file whose Authenticode signature Windows trusts. Revocation is not
// checked online; the hash already comes from the HTTPS manifest.
func authenticodeFingerprint(path string) ([]byte, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	file := windows.WinTrustFileInfo{FilePath: p}
	file.Size = uint32(unsafe.Sizeof(file))
	data := windows.WinTrustData{
		UIChoice:                        windows.WTD_UI_NONE,
		RevocationChecks:                windows.WTD_REVOKE_NONE,
		UnionChoice:                     windows.WTD_CHOICE_FILE,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&file),
		StateAction:                     windows.WTD_STATEACTION_VERIFY,
		ProvFlags:                       windows.WTD_REVOCATION_CHECK_NONE | windows.WTD_CACHE_ONLY_URL_RETRIEVAL,
	}
	data.Size = uint32(unsafe.Sizeof(data))
	verr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	defer func() {
		data.StateAction = windows.WTD_STATEACTION_CLOSE
		windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	}()
	if verr != nil {
		return nil, verr
	}
	prov, _, _ := procProvDataFromStateData.Call(uintptr(data.StateData))
	if prov == 0 {
		return nil, errors.New("no provider data")
	}
	sgnr, _, _ := procProvSignerFromChain.Call(prov, 0, 0, 0)
	if sgnr == 0 {
		return nil, errors.New("no signer")
	}
	s := *(**cryptProviderSigner)(unsafe.Pointer(&sgnr)) // memory owned by the trust state
	if s.CertCount == 0 || s.CertChain == nil || s.CertChain.Cert == nil || s.CertChain.Cert.CertInfo == nil {
		return nil, errors.New("no signer certificate")
	}
	cert := s.CertChain.Cert
	if cert.EncodedCert == nil || cert.Length == 0 || cert.Length > 1<<20 {
		return nil, errors.New("invalid signing certificate")
	}
	digest := sha256.Sum256(unsafe.Slice(cert.EncodedCert, cert.Length))
	return digest[:], nil
}
