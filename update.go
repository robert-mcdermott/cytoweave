package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const updateRepository = "robert-mcdermott/cytoweave"
const updateReleases = "https://github.com/" + updateRepository + "/releases"
const updateAPI = "https://api.github.com/repos/" + updateRepository + "/releases/latest"
const maxUpdateSize int64 = 256 << 20

var stableVersion = regexp.MustCompile("^v?(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$")

type githubRelease struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

type updateInfo struct {
	Current    string `json:"current"`
	Latest     string `json:"latest,omitempty"`
	Available  bool   `json:"available"`
	CanInstall bool   `json:"canInstall"`
	URL        string `json:"url"`
	Reason     string `json:"reason,omitempty"`
}

type updater struct {
	mu      sync.Mutex
	cached  updateInfo
	checked time.Time
	busy    bool
	cfg     config
	port    int
	restart chan *os.File
}

func newUpdater(cfg config) *updater {
	return &updater{cfg: cfg, restart: make(chan *os.File, 1)}
}

func newerVersion(current, latest string) bool {
	a, b := stableVersion.FindStringSubmatch(current), stableVersion.FindStringSubmatch(latest)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, e1 := strconv.ParseUint(a[i], 10, 64)
		y, e2 := strconv.ParseUint(b[i], 10, 64)
		if e1 != nil || e2 != nil {
			return false
		}
		if x != y {
			return y > x
		}
	}
	return false
}

func updateAsset() string {
	name := "cytoweave-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func executableTarget() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// The updater never sends workspace data. Redirects are restricted to HTTPS
// GitHub release storage, and the download URLs are built from validated tags.
func updateClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			host := req.URL.Hostname()
			if len(via) >= 10 || req.URL.Scheme != "https" ||
				(host != "github.com" && host != "api.github.com" && !strings.HasSuffix(host, ".githubusercontent.com")) {
				return errors.New("unexpected update download redirect")
			}
			return nil
		},
	}
}

func getUpdate(ctx context.Context, address string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "CytoWeave/"+version)
	return updateClient().Do(req)
}

func releaseUpdate(r githubRelease, current string, asset string) updateInfo {
	result := updateInfo{Current: current, URL: updateReleases}
	if r.Draft || r.Prerelease || stableVersion.FindStringSubmatch(r.Tag) == nil || !strings.HasPrefix(r.Tag, "v") {
		return result
	}
	result.Latest = strings.TrimPrefix(r.Tag, "v")
	result.Available = newerVersion(current, r.Tag)
	if !result.Available {
		return result
	}
	result.URL = updateReleases + "/tag/" + r.Tag
	binary, checksum := false, false
	for _, a := range r.Assets {
		binary = binary || a.Name == asset
		checksum = checksum || a.Name == "SHA256SUMS"
	}
	result.CanInstall = binary && checksum
	if !result.CanInstall {
		result.Reason = "This release does not provide a verified executable for your platform."
	}
	return result
}

func (u *updater) check(ctx context.Context, force bool) (updateInfo, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !force && !u.checked.IsZero() && time.Since(u.checked) < 15*time.Minute {
		return u.cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := getUpdate(ctx, updateAPI)
	if err != nil {
		return updateInfo{}, err
	}
	defer response.Body.Close()
	var result updateInfo
	switch response.StatusCode {
	case http.StatusNotFound:
		result = updateInfo{Current: version, URL: updateReleases, Reason: "No published release is available yet."}
	case http.StatusOK:
		var release githubRelease
		if err := json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(&release); err != nil {
			return result, err
		}
		result = releaseUpdate(release, version, updateAsset())
	default:
		return result, fmt.Errorf("GitHub returned HTTP %d", response.StatusCode)
	}
	if result.CanInstall {
		exe, err := executableTarget()
		if err != nil {
			result.CanInstall = false
			result.Reason = "Cannot locate the running executable."
		} else if runtime.GOOS == "darwin" && strings.Contains(exe, ".app"+string(os.PathSeparator)) {
			result.CanInstall = false
			result.Reason = "Download the new macOS application bundle from the release page."
		}
	}
	u.cached, u.checked = result, time.Now()
	return result, nil
}

func expectedUpdateHash(manifest, asset string) ([]byte, error) {
	var hash []byte
	count := 0
	scanner := bufio.NewScanner(strings.NewReader(manifest))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != asset {
			continue
		}
		count++
		value, err := hex.DecodeString(fields[0])
		if err != nil || len(value) != sha256.Size {
			return nil, errors.New("invalid SHA-256 entry")
		}
		hash = value
	}
	if scanner.Err() != nil || count != 1 {
		return nil, errors.New("expected exactly one SHA-256 entry for the executable")
	}
	return hash, nil
}

func downloadUpdate(ctx context.Context, release updateInfo, dest string) (string, error) {
	base := updateReleases + "/download/v" + release.Latest + "/"
	response, err := getUpdate(ctx, base+"SHA256SUMS")
	if err != nil {
		return "", err
	}
	manifest, readErr := io.ReadAll(io.LimitReader(response.Body, (128<<10)+1))
	response.Body.Close()
	if response.StatusCode != http.StatusOK || readErr != nil || len(manifest) > 128<<10 {
		return "", errors.New("could not download the release checksums")
	}
	hash, err := expectedUpdateHash(string(manifest), updateAsset())
	if err != nil {
		return "", err
	}
	response, err = getUpdate(ctx, base+updateAsset())
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("executable download returned HTTP %d", response.StatusCode)
	}
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, digest), io.LimitReader(response.Body, maxUpdateSize+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || n == 0 || n > maxUpdateSize {
		return "", errors.New("incomplete or oversized executable download")
	}
	if hex.EncodeToString(digest.Sum(nil)) != hex.EncodeToString(hash) {
		return "", errors.New("update checksum did not match; the executable was not replaced")
	}
	return hex.EncodeToString(hash), nil
}

func copyUpdateHelper(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func updateFileName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func (u *updater) restartArgs() []string {
	cfg := u.cfg
	// Reuse the same browser window and localhost origin, without importing
	// command-line samples a second time.
	args := []string{"--host", cfg.host, "--port", strconv.Itoa(u.port), "--window", "none", "--data-dir", cfg.dataDir}
	if cfg.noStore {
		args = append(args, "--no-library")
	}
	if cfg.noCirro {
		args = append(args, "--no-cirro")
	}
	if cfg.watch != "" {
		args = append(args, "--watch", cfg.watch, "--watch-interval", cfg.watchEvery.String())
	}
	return args
}

func (u *updater) prepare(ctx context.Context, latest string) (*os.File, error) {
	release, err := u.check(ctx, true)
	if err != nil {
		return nil, err
	}
	if !release.CanInstall || !release.Available || release.Latest != latest {
		return nil, errors.New("the requested release is no longer available for automatic installation")
	}
	target, err := executableTarget()
	if err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(target), ".cytoweave-update-")
	if err != nil {
		return nil, fmt.Errorf("cannot write beside the running executable: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(stage)
		}
	}()
	replacement := filepath.Join(stage, updateFileName("replacement"))
	helper := filepath.Join(stage, updateFileName("helper"))
	hash, err := downloadUpdate(ctx, release, replacement)
	if err != nil {
		return nil, err
	}
	if original, err := os.Stat(target); err == nil {
		if err := os.Chmod(replacement, original.Mode().Perm()); err != nil {
			return nil, err
		}
	}
	if err := copyUpdateHelper(target, helper); err != nil {
		return nil, err
	}
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	args := []string{"--apply-update", target, stage, hash, release.Latest}
	args = append(args, u.restartArgs()...)
	cmd := exec.Command(helper, args...)
	cmd.Stdin = read
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Start()
	read.Close()
	if err != nil {
		write.Close()
		return nil, err
	}
	cmd.Process.Release()
	keep = true
	return write, nil
}

func (u *updater) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/update", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRequest(r) {
			writeError(w, http.StatusForbidden, "Updates are only available on this computer.")
			return
		}
		result, err := u.check(r.Context(), r.URL.Query().Get("force") == "1")
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, result)
	})
	mux.HandleFunc("POST /api/update", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRequest(r) || r.Header.Get("X-CytoWeave-Update") != "confirmed" {
			writeError(w, http.StatusForbidden, "Explicit local confirmation is required.")
			return
		}
		var req struct {
			Version string `json:"version"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "Invalid update request.")
			return
		}
		u.mu.Lock()
		if u.busy {
			u.mu.Unlock()
			writeError(w, http.StatusConflict, "An update is already in progress.")
			return
		}
		u.busy = true
		u.mu.Unlock()
		pipe, err := u.prepare(r.Context(), req.Version)
		if err != nil {
			u.mu.Lock()
			u.busy = false
			u.mu.Unlock()
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"restarting": true})
		http.NewResponseController(w).Flush()
		u.restart <- pipe
	})
}

func renameAfterExit(source, dest string) error {
	var err error
	for i := 0; i < 80; i++ {
		err = os.Rename(source, dest)
		if err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}

// The separate helper waits for an explicit restart signal after the local
// server has shut down, then waits for Windows to release the original exe.
func applyUpdate(args []string) error {
	if len(args) < 4 {
		return errors.New("invalid updater arguments")
	}
	target, stage, hash, latest := args[0], args[1], args[2], args[3]
	if filepath.Dir(stage) != filepath.Dir(target) || !strings.HasPrefix(filepath.Base(stage), ".cytoweave-update-") {
		return errors.New("invalid updater staging directory")
	}
	self, err := executableTarget()
	if err != nil || self != filepath.Join(stage, updateFileName("helper")) {
		return errors.New("updater must run from its staging directory")
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || line != "apply\n" {
		return errors.New("update cancelled before shutdown")
	}
	replacement := filepath.Join(stage, updateFileName("replacement"))
	backup := filepath.Join(stage, updateFileName("previous"))
	data, err := os.Open(replacement)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(h, data)
	data.Close()
	if err != nil || hex.EncodeToString(h.Sum(nil)) != hash {
		return errors.New("staged executable checksum mismatch")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	output, runErr := exec.CommandContext(ctx, replacement, "--version").Output()
	cancel()
	if runErr != nil || strings.TrimSpace(string(output)) != "cytoweave "+latest {
		return errors.New("downloaded executable failed its version check")
	}
	if err := renameAfterExit(target, backup); err != nil {
		return fmt.Errorf("cannot move the old executable; it was not replaced: %w", err)
	}
	if err := os.Rename(replacement, target); err != nil {
		if restoreErr := os.Rename(backup, target); restoreErr != nil {
			return fmt.Errorf("replacement failed; original executable is at %s: %w", backup, restoreErr)
		}
		return err
	}
	cmd := exec.Command(target, args[4:]...)
	cmd.Env = append(os.Environ(), "CYTOWEAVE_UPDATE_CLEANUP="+stage)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err == nil {
		if waitForUpdateServer(args[4:], latest) {
			cmd.Process.Release()
			if err := os.Remove(backup); err == nil {
				_ = os.WriteFile(filepath.Join(stage, "done"), nil, 0600)
			}
			return nil
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	if moveErr := renameAfterExit(target, replacement); moveErr != nil {
		return fmt.Errorf("restart failed; previous executable is at %s: %w", backup, moveErr)
	}
	if restoreErr := os.Rename(backup, target); restoreErr != nil {
		return fmt.Errorf("restart failed; previous executable is at %s: %w", backup, restoreErr)
	}
	return errors.New("the new server did not start; the previous executable was restored")
}

func waitForUpdateServer(args []string, latest string) bool {
	// restartArgs always supplies --host and --port first.
	if len(args) < 4 || args[0] != "--host" || args[2] != "--port" {
		return false
	}
	address := "http://" + net.JoinHostPort(args[1], args[3]) + "/api/info"
	client := http.Client{Timeout: 500 * time.Millisecond}
	for i := 0; i < 50; i++ {
		response, err := client.Get(address)
		if err == nil {
			var body info
			err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&body)
			response.Body.Close()
			if response.StatusCode == http.StatusOK && err == nil && body.Name == "CytoWeave" && body.Version == latest {
				return true
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

// Reopen the unchanged or restored executable even if preparation failed
// after shutdown. Never launch a different file on a failed update.
func restartPrevious(args []string) {
	if len(args) < 4 {
		return
	}
	target, stage := args[0], args[1]
	self, err := executableTarget()
	if err != nil || filepath.Dir(stage) != filepath.Dir(target) || !strings.HasPrefix(filepath.Base(stage), ".cytoweave-update-") || self != filepath.Join(stage, updateFileName("helper")) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	output, err := exec.CommandContext(ctx, target, "--version").Output()
	cancel()
	if err != nil || strings.TrimSpace(string(output)) != "cytoweave "+version {
		return
	}
	cmd := exec.Command(target, args[4:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err == nil {
		cmd.Process.Release()
	}
}

func cleanupUpdateStage() {
	stage := os.Getenv("CYTOWEAVE_UPDATE_CLEANUP")
	exe, err := executableTarget()
	if err != nil || stage == "" || filepath.Dir(stage) != filepath.Dir(exe) || !strings.HasPrefix(filepath.Base(stage), ".cytoweave-update-") {
		return
	}
	go func() {
		helper := filepath.Join(stage, updateFileName("helper"))
		marker := filepath.Join(stage, "done")
		// Only clean up after the helper has confirmed the new server and removed
		// the backup. On Windows the helper itself remains locked until exit.
		for i := 0; i < 240; i++ {
			if _, err := os.Stat(marker); err == nil {
				if err := os.Remove(helper); err == nil || errors.Is(err, os.ErrNotExist) {
					_ = os.Remove(marker)
					_ = os.Remove(stage)
					return
				}
			}
			time.Sleep(250 * time.Millisecond)
		}
	}()
}
