package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"agentlink/internal/directory"
	"agentlink/internal/lan"
	"agentlink/internal/team"
)

const (
	lanMaxBodyBytes        = 4 << 20
	lanDefaultSyncInterval = 120 * time.Second
	lanDefaultBackupPeriod = 10 * time.Minute
	lanMaxPollTimeoutMS    = 120000
	lanDefaultPollMS       = 120000
	lanRPCTimeout          = 10 * time.Second
	lanPollHTTPTimeout     = 135 * time.Second
	lanBackupHTTPTimeout   = 30 * time.Second
	lanDirTimeout          = 5 * time.Second
	lanMaxMachineNameRunes = 64
	lanTeamFileName        = "lan-team.txt"
	lanBackupsDirName      = "lan-backups"
)

var teamConfirmLanMigrate = confirmTeamLanMigrate

type migratedSnapshotCache struct {
	targetPeerID string
	snap         team.ProjectSnapshot
	expiresAt    time.Time
}

const lanMigratedCacheTTL = 5 * time.Minute

type lanProtocolMismatchError struct {
	LocalVersion  int
	RemoteVersion int
}

func (e *lanProtocolMismatchError) Error() string {
	return fmt.Sprintf("LAN protocol version mismatch (local=%d remote=%d); upgrade required", e.LocalVersion, e.RemoteVersion)
}

type lanHTTPError struct {
	StatusCode int
	Message    string
}

func (e *lanHTTPError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("LAN request failed with HTTP %d", e.StatusCode)
}

type lanManager struct {
	home  string
	store *team.Store
	cb    lanManagerCallbacks

	mu     sync.Mutex
	id     *lan.Identity
	ln     net.Listener
	srv    *http.Server
	addr   string
	port   int
	ctx    context.Context
	cancel context.CancelFunc
	pumps  map[string]context.CancelFunc
	wg     sync.WaitGroup

	syncWake          chan struct{}
	regMu             sync.Mutex
	wakeMu            sync.Mutex
	remoteWake        chan struct{}
	migMu             sync.Mutex
	migratedSnapshots map[string]migratedSnapshotCache
	revMu             sync.Mutex
	backupRevs        map[string]string
	transportMu       sync.Mutex
	transports        map[string]*http.Transport
}

func newLanManager(home string, s *team.Store, cb lanManagerCallbacks) *lanManager {
	if cb.now == nil {
		cb.now = time.Now
	}
	if cb.confirmMigrate == nil {
		cb.confirmMigrate = teamConfirmLanMigrate
	}
	return &lanManager{
		home:              home,
		store:             s,
		cb:                cb,
		pumps:             make(map[string]context.CancelFunc),
		syncWake:          make(chan struct{}, 1),
		remoteWake:        make(chan struct{}),
		migratedSnapshots: make(map[string]migratedSnapshotCache),
		backupRevs:        make(map[string]string),
		transports:        make(map[string]*http.Transport),
	}
}

func lanLoopbackMode() bool {
	return strings.TrimSpace(os.Getenv("AGENTLINK_LAN_LOOPBACK")) == "1"
}

func lanListenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("AGENTLINK_LAN_ADDR")); addr != "" {
		return addr
	}
	if lanLoopbackMode() {
		return "127.0.0.1:0"
	}
	return lanDefaultListenAddr
}

func lanSyncInterval() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AGENTLINK_LAN_SYNC_INTERVAL_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return lanDefaultSyncInterval
}

func lanBackupInterval() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AGENTLINK_LAN_BACKUP_INTERVAL_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return lanDefaultBackupPeriod
}

func (m *lanManager) now() time.Time {
	if m.cb.now != nil {
		return m.cb.now()
	}
	return time.Now()
}

func (m *lanManager) defaultMachineName() string {
	if name, err := m.store.GetLocalMachineName(); err == nil {
		if cleaned := sanitizeLanMachineName(name); cleaned != "" {
			return cleaned
		}
	}
	if host, err := os.Hostname(); err == nil {
		if cleaned := sanitizeLanMachineName(host); cleaned != "" {
			return cleaned
		}
	}
	return "agentlink-pc"
}

func sanitizeLanMachineName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsControl(r) || r == utf8.RuneError {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(cleaned) > lanMaxMachineNameRunes {
		runes := []rune(cleaned)
		cleaned = strings.TrimSpace(string(runes[:lanMaxMachineNameRunes]))
	}
	return cleaned
}

func (m *lanManager) identityDir() string {
	return filepath.Join(m.home, "lan")
}

// ensureIdentity lazily loads or creates machine-id.{key,pem}.
// MUST NEVER be called in pure-local mode.
func (m *lanManager) ensureIdentity() (*lan.Identity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id != nil {
		return m.id, nil
	}
	id, err := lan.LoadOrCreateIdentity(m.identityDir())
	if err != nil {
		return nil, err
	}
	m.id = id
	return id, nil
}

// peekIdentity returns the machine identity only if already cached or both
// identity files already exist on disk. It never creates files.
func (m *lanManager) peekIdentity() *lan.Identity {
	m.mu.Lock()
	if m.id != nil {
		id := m.id
		m.mu.Unlock()
		return id
	}
	m.mu.Unlock()

	dir := m.identityDir()
	keyPath := filepath.Join(dir, "machine-id.key")
	certPath := filepath.Join(dir, "machine-id.pem")
	if _, err := os.Lstat(keyPath); err != nil {
		return nil
	}
	if _, err := os.Lstat(certPath); err != nil {
		return nil
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return nil
	}
	return id
}

func (m *lanManager) hasLanActivity() (bool, error) {
	if shared, err := m.store.ListLanSharedProjects(); err != nil {
		return false, err
	} else if len(shared) > 0 {
		return true, nil
	}
	if remote, err := m.store.ListRemoteProjects(); err != nil {
		return false, err
	} else if len(remote) > 0 {
		return true, nil
	}
	if backups, err := m.store.ListEnabledBackups(); err != nil {
		return false, err
	} else if len(backups) > 0 {
		return true, nil
	}
	return false, nil
}

func (m *lanManager) listenPort() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.port
}

func (m *lanManager) listenAddr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addr
}

func (m *lanManager) ensureListener() error {
	id, err := m.ensureIdentity()
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.srv != nil {
		m.mu.Unlock()
		return nil
	}
	ln, err := net.Listen("tcp", lanListenAddr())
	if err != nil {
		m.mu.Unlock()
		return err
	}
	tlsLn := tls.NewListener(ln, lan.ServerTLSConfig(id))
	srv := &http.Server{
		Handler:           m.lanHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       150 * time.Second,
	}
	m.ln = ln
	m.srv = srv
	m.addr = ln.Addr().String()
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		m.port = tcpAddr.Port
	}
	m.mu.Unlock()

	go func() {
		_ = srv.Serve(tlsLn)
	}()
	return nil
}

func (m *lanManager) stopListenerIfIdle() {
	shared, err := m.store.ListLanSharedProjects()
	if err != nil || len(shared) > 0 {
		return
	}
	m.stopListener()
}

func (m *lanManager) stopListener() {
	m.mu.Lock()
	srv := m.srv
	ln := m.ln
	m.srv = nil
	m.ln = nil
	m.addr = ""
	m.port = 0
	m.mu.Unlock()

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func (m *lanManager) remoteWakeChan() <-chan struct{} {
	m.wakeMu.Lock()
	ch := m.remoteWake
	m.wakeMu.Unlock()
	return ch
}

func (m *lanManager) notifyRemoteWaiters() {
	m.wakeMu.Lock()
	old := m.remoteWake
	m.remoteWake = make(chan struct{})
	m.wakeMu.Unlock()
	close(old)
}

func (m *lanManager) wakeSync() {
	select {
	case m.syncWake <- struct{}{}:
	default:
	}
}

func (m *lanManager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.cancel != nil {
		m.mu.Unlock()
		return
	}
	childCtx, cancel := context.WithCancel(ctx)
	m.ctx = childCtx
	m.cancel = cancel
	m.mu.Unlock()

	m.wg.Add(2)
	go m.supervisorLoop(childCtx)
	go m.backupLoop(childCtx)
}

func (m *lanManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.ctx = nil
	for proj, pumpCancel := range m.pumps {
		pumpCancel()
		delete(m.pumps, proj)
	}
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
	m.stopListener()
	m.closeTransports()
}

const lanMaxCachedTransports = 64

func (m *lanManager) httpClientFor(id *lan.Identity, centerPin string, timeout time.Duration) *http.Client {
	key := strings.ToLower(strings.TrimSpace(centerPin)) + ":" + strings.ToLower(strings.TrimSpace(id.MachineID))
	m.transportMu.Lock()
	if m.transports == nil {
		m.transports = make(map[string]*http.Transport)
	}
	tr := m.transports[key]
	if tr == nil {
		if len(m.transports) >= lanMaxCachedTransports {
			for k, old := range m.transports {
				old.CloseIdleConnections()
				delete(m.transports, k)
			}
		}
		tr = lan.NewTransport(id, centerPin)
		m.transports[key] = tr
	}
	m.transportMu.Unlock()
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (m *lanManager) closeTransports() {
	m.transportMu.Lock()
	for k, tr := range m.transports {
		tr.CloseIdleConnections()
		delete(m.transports, k)
	}
	m.transportMu.Unlock()
}

func (m *lanManager) supervisorLoop(ctx context.Context) {
	defer m.wg.Done()
	m.syncOnce(ctx)

	ticker := time.NewTicker(lanSyncInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.syncWake:
			m.syncOnce(ctx)
		case <-ticker.C:
			m.syncOnce(ctx)
		}
	}
}

func (m *lanManager) backupLoop(ctx context.Context) {
	defer m.wg.Done()
	ticker := time.NewTicker(lanBackupInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			active, err := m.hasLanActivity()
			if err != nil || !active {
				continue
			}
			backups, err := m.store.ListEnabledBackups()
			if err != nil || len(backups) == 0 {
				continue
			}
			for _, b := range backups {
				if ctx.Err() != nil {
					return
				}
				_, _ = m.pullBackupOnce(ctx, b.Project)
			}
		}
	}
}

func (m *lanManager) syncOnce(ctx context.Context) {
	active, err := m.hasLanActivity()
	if err != nil || !active {
		m.stopListener()
		m.reconcilePumps(ctx, nil)
		return
	}

	shared, err := m.store.ListLanSharedProjects()
	if err == nil {
		if len(shared) > 0 {
			_ = m.ensureListener()
			if dirURL := m.localDirectoryURL(); dirURL != "" {
				_ = m.publishSharedProjects(ctx, dirURL, shared)
			}
		} else {
			m.stopListener()
		}
	}

	remote, err := m.store.ListRemoteProjects()
	if err == nil {
		m.reconcilePumps(ctx, remote)
	}
}

func (m *lanManager) reconcilePumps(ctx context.Context, remote []team.RemoteProject) {
	want := make(map[string]struct{}, len(remote))
	for _, rp := range remote {
		want[rp.Project] = struct{}{}
	}

	m.mu.Lock()
	if m.ctx == nil || ctx.Err() != nil {
		for proj, cancel := range m.pumps {
			cancel()
			delete(m.pumps, proj)
		}
		m.mu.Unlock()
		return
	}
	for proj, cancel := range m.pumps {
		if _, ok := want[proj]; !ok {
			cancel()
			delete(m.pumps, proj)
		}
	}
	for proj := range want {
		if _, exists := m.pumps[proj]; exists {
			continue
		}
		pumpCtx, pumpCancel := context.WithCancel(m.ctx)
		m.pumps[proj] = pumpCancel
		m.wg.Add(1)
		go m.runRemotePump(pumpCtx, proj)
	}
	m.mu.Unlock()
}

func (m *lanManager) localDirectoryURL() string {
	urlStr, err := m.store.GetLocalDirectoryURL()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(urlStr)
}

func (m *lanManager) packageRegistryURL() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	exeDir := filepath.Dir(exe)
	candidates := []string{
		filepath.Join(exeDir, "registry-server.txt"),
		filepath.Join(exeDir, "..", "..", "registry-server.txt"),
	}
	for _, p := range candidates {
		data, err := readTeamLanSafeFile(p, 4096)
		if err != nil {
			continue
		}
		raw := strings.TrimSpace(string(data))
		if raw == "" {
			continue
		}
		if err := directory.ValidateBaseURL(raw); err == nil {
			return raw
		}
	}
	return ""
}

func (m *lanManager) publishSharedProjects(ctx context.Context, dirURL string, shared []team.LanProjectConfig) error {
	dirURL = strings.TrimSpace(dirURL)
	if dirURL == "" || len(shared) == 0 {
		return nil
	}
	m.regMu.Lock()
	defer m.regMu.Unlock()
	id, err := m.ensureIdentity()
	if err != nil {
		return err
	}
	port := m.listenPort()
	if port <= 0 {
		return errors.New("LAN listener port is not active")
	}
	ip, err := m.detectAnnouncementIPFor(port, dirURL)
	if err != nil {
		return err
	}
	client, err := directory.NewClient(dirURL, lanDirTimeout)
	if err != nil {
		return err
	}
	defer client.Close()
	now := m.now()
	loopback := lanLoopbackMode()
	var firstErr error
	for _, sp := range shared {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		loc := strings.TrimSpace(sp.Locator)
		if loc == "" {
			continue
		}
		ann, err := directory.Sign(id.PrivKey, directory.KeyFor(loc), ip, port, now, false, loopback)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := client.Publish(ctx, ann); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *lanManager) withdrawSharedProject(ctx context.Context, locator string) {
	loc := strings.TrimSpace(locator)
	if loc == "" {
		return
	}
	dirURL := m.localDirectoryURL()
	if dirURL == "" {
		return
	}
	id := m.peekIdentity()
	if id == nil {
		return
	}
	client, err := directory.NewClient(dirURL, lanDirTimeout)
	if err != nil {
		return
	}
	defer client.Close()
	ann, err := directory.Sign(id.PrivKey, directory.KeyFor(loc), "", 0, m.now(), true, lanLoopbackMode())
	if err != nil {
		return
	}
	pCtx, cancel := context.WithTimeout(ctx, lanDirTimeout)
	defer cancel()
	_ = client.Publish(pCtx, ann)
}

func (m *lanManager) detectAnnouncementIP(port int) (string, error) {
	return m.detectAnnouncementIPFor(port, m.localDirectoryURL())
}

func isVirtualAdapterName(name string) bool {
	low := strings.ToLower(name)
	for _, kw := range []string{"docker", "wsl", "vethernet", "virtualbox", "vmware", "hyper-v", "tun", "tap", "tailscale", "zerotier", "veth", "br-"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isRFC1918IPv4Addr(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return ip4[0] == 10 ||
		(ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31) ||
		(ip4[0] == 192 && ip4[1] == 168)
}

func routePreferredPrivateIPv4(dirURL string) string {
	raw := strings.TrimSpace(dirURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	// UDP dial does not send packets; it only queries the OS routing table.
	conn, err := net.DialTimeout("udp", net.JoinHostPort(u.Hostname(), port), 200*time.Millisecond)
	if err != nil {
		return ""
	}
	defer conn.Close()
	udpAddr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || udpAddr.IP == nil || !isRFC1918IPv4Addr(udpAddr.IP) {
		return ""
	}
	return udpAddr.IP.To4().String()
}

func rankedLocalPrivateIPv4s() ([]string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return lan.LocalPrivateIPv4s()
	}
	type candidate struct {
		ip      string
		virtual bool
	}
	seen := make(map[string]candidate)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		virt := isVirtualAdapterName(iface.Name)
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if !isRFC1918IPv4Addr(ip) {
				continue
			}
			s := ip.To4().String()
			if prev, exists := seen[s]; !exists || (prev.virtual && !virt) {
				seen[s] = candidate{ip: s, virtual: virt}
			}
		}
	}
	list := make([]candidate, 0, len(seen))
	for _, c := range seen {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].virtual != list[j].virtual {
			return !list[i].virtual
		}
		return list[i].ip < list[j].ip
	})
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, c.ip)
	}
	return out, nil
}

func (m *lanManager) detectAnnouncementIPFor(port int, dirURL string) (string, error) {
	if lanLoopbackMode() {
		if port > 0 {
			return "127.0.0.1", nil
		}
		return "", nil
	}
	if preferred := routePreferredPrivateIPv4(dirURL); preferred != "" {
		return preferred, nil
	}
	ips, err := rankedLocalPrivateIPv4s()
	if err == nil && len(ips) > 0 {
		return ips[0], nil
	}
	if port == 0 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return "", errors.New("no RFC 1918 private IPv4 address found for LAN listener")
}

func (m *lanManager) registerAndDiscover(ctx context.Context, cfg team.LanTeamConfig) error {
	m.regMu.Lock()
	defer m.regMu.Unlock()
	id, err := m.ensureIdentity()
	if err != nil {
		return err
	}
	client, err := directory.NewClient(cfg.DirectoryURL, lanDirTimeout)
	if err != nil {
		return err
	}
	defer client.Close()
	port := m.listenPort()
	ip, err := m.detectAnnouncementIPFor(port, cfg.DirectoryURL)
	if err != nil {
		return err
	}
	name := m.defaultMachineName()
	now := m.now()
	loopback := lanLoopbackMode()

	ann, err := directory.SignMachine(id.PrivKey, cfg.TeamKey, name, ip, port, now, false, loopback)
	if err != nil {
		return err
	}
	if err := client.RegisterMachineWithInvite(ctx, ann, cfg.InviteToken); err != nil {
		return err
	}
	_ = m.store.UpdateLanTeamRegistration(ip, now.Unix())

	if err := m.refreshMachines(ctx, client, id, cfg.TeamKey, now, loopback); err != nil {
		return err
	}
	m.discoverPeerProjects(ctx, id, cfg)
	return nil
}

func (m *lanManager) refreshMachines(ctx context.Context, client *directory.Client, id *lan.Identity, teamKey string, now time.Time, loopback bool) error {
	machines, err := client.ListMachines(ctx, teamKey, now, loopback)
	if err != nil {
		return err
	}
	for _, ma := range machines {
		if strings.EqualFold(ma.MachineID, id.MachineID) {
			continue
		}
		lastSeen := ma.Issued / 1000
		if lastSeen <= 0 {
			lastSeen = now.Unix()
		}
		_ = m.store.UpsertLanMachine(team.LanMachine{
			MachineID:   ma.MachineID,
			MachineName: ma.MachineName,
			PublicKey:   ma.PublicKey,
			IP:          ma.IP,
			Port:        ma.Port,
			State:       "ACTIVE",
			LastSeenAt:  lastSeen,
			UpdatedAt:   now.Unix(),
			IssuedMS:    ma.Issued,
		})
	}
	return nil
}

func (m *lanManager) discoverPeerProjects(ctx context.Context, id *lan.Identity, cfg team.LanTeamConfig) {
	machines, err := m.store.ListLanMachines()
	if err != nil {
		return
	}
	for _, ma := range machines {
		if ctx.Err() != nil {
			return
		}
		if ma.State != "ACTIVE" || ma.Port <= 0 || ma.IP == "" || strings.EqualFold(ma.MachineID, id.MachineID) {
			continue
		}
		addr := net.JoinHostPort(ma.IP, strconv.Itoa(ma.Port))
		var reply lanProjectsReply
		if err := m.doLANJSON(ctx, id, ma.MachineID, addr, "/v1/lan/projects", struct{}{}, lanDirTimeout, &reply); err != nil {
			continue
		}
		nowUnix := m.now().Unix()
		for _, sum := range reply.Projects {
			if sum.Project == "" {
				continue
			}
			// Never register our own active local project as a remote project.
			if localCfg, err := m.store.GetLanProject(sum.Project); err == nil && !localCfg.Retired {
				continue
			}
			existing, err := m.store.GetRemoteProject(sum.Project)
			if err != nil {
				_ = m.store.SaveRemoteProject(team.RemoteProject{
					Project:         sum.Project,
					Name:            sum.Name,
					Locator:         sum.Locator,
					CenterPin:       ma.MachineID,
					CenterAddrs:     []string{addr},
					DirectoryURL:    cfg.DirectoryURL,
					LanEpoch:        sum.LanEpoch,
					State:           "DISCOVERED",
					LastConnectedAt: nowUnix,
				})
				continue
			}
			if strings.EqualFold(existing.CenterPin, ma.MachineID) {
				addrs := mergeAddrFront(existing.CenterAddrs, addr)
				_ = m.store.UpdateRemoteProjectStatus(sum.Project, addrs, sum.LanEpoch, nowUnix, "")
			} else if sum.LanEpoch > existing.LanEpoch {
				existing.Name = sum.Name
				existing.Locator = sum.Locator
				existing.CenterPin = ma.MachineID
				existing.CenterAddrs = []string{addr}
				existing.DirectoryURL = cfg.DirectoryURL
				existing.LanEpoch = sum.LanEpoch
				existing.LastConnectedAt = nowUnix
				existing.LastError = ""
				_ = m.store.SaveRemoteProject(existing)
			}
		}
	}
}

func mergeAddrFront(existing []string, front string) []string {
	out := make([]string, 0, len(existing)+1)
	if front != "" {
		out = append(out, front)
	}
	for _, a := range existing {
		if a == "" || a == front {
			continue
		}
		out = append(out, a)
	}
	return out
}

func (m *lanManager) runRemotePump(ctx context.Context, project string) {
	defer m.wg.Done()
	backoff := time.Second
	samePendingBackoff := time.Second
	var knownIDs []string
	lastPendingSig := ""
	var lastEpoch int64
	var lastStatusWrite int64
	hadErr := false

	for {
		if ctx.Err() != nil {
			return
		}
		m.flushOutboxForProject(ctx, project)

		rp, err := m.store.GetRemoteProject(project)
		if err != nil {
			return
		}
		id, err := m.ensureIdentity()
		if err != nil {
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		req := lanPollDispatchRequest{
			Project:     project,
			TimeoutMS:   lanDefaultPollMS,
			MachineName: m.defaultMachineName(),
			KnownIDs:    knownIDs,
		}
		var reply lanPollDispatchReply
		callStart := m.now()
		err = m.callRemoteWithRetry(ctx, id, rp, "/v1/lan/poll-dispatch", req, lanPollHTTPTimeout, &reply)
		callElapsed := m.now().Sub(callStart)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			hadErr = true
			_ = m.store.UpdateRemoteProjectStatus(project, nil, 0, 0, err.Error())
			lastStatusWrite = m.now().Unix()
			wait := backoff
			if !isLanConnectionFailure(err) {
				wait = 5 * time.Second
			}
			if !sleepCtx(ctx, wait) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		backoff = time.Second
		nowUnix := m.now().Unix()
		if hadErr || reply.LanEpoch != lastEpoch || nowUnix-lastStatusWrite >= 30 {
			_ = m.store.UpdateRemoteProjectStatus(project, nil, reply.LanEpoch, nowUnix, "")
			lastEpoch = reply.LanEpoch
			lastStatusWrite = nowUnix
			hadErr = false
		}

		ids := make([]string, 0, len(reply.Pending))
		for _, item := range reply.Pending {
			mid := strings.ToLower(strings.TrimSpace(item.MessageID))
			if mid != "" {
				ids = append(ids, mid)
			}
		}
		sort.Strings(ids)
		sig := strings.Join(ids, ",")
		if len(reply.Pending) > 0 && m.cb.onRemotePending != nil {
			m.cb.onRemotePending(project, reply.Pending)
		}
		// Defense-in-depth: if an older center ignores KnownIDs and returns the exact
		// same unconsumed pending set immediately, back off to avoid CPU/socket spin.
		if len(reply.Pending) > 0 && sig == lastPendingSig {
			if callElapsed < time.Second {
				if !sleepCtx(ctx, samePendingBackoff) {
					return
				}
				samePendingBackoff = nextSamePendingBackoff(samePendingBackoff)
			} else {
				samePendingBackoff = time.Second
			}
		} else {
			samePendingBackoff = time.Second
			lastPendingSig = sig
			knownIDs = ids
		}
	}
}

func nextSamePendingBackoff(cur time.Duration) time.Duration {
	switch {
	case cur < 2*time.Second:
		return 2 * time.Second
	case cur < 5*time.Second:
		return 5 * time.Second
	default:
		return 15 * time.Second
	}
}

func hasNewPendingDispatch(pending []team.PendingDispatch, known map[string]struct{}) bool {
	if len(pending) == 0 {
		return false
	}
	if len(known) == 0 {
		return true
	}
	for _, item := range pending {
		mid := strings.ToLower(strings.TrimSpace(item.MessageID))
		if mid == "" {
			continue
		}
		if _, ok := known[mid]; !ok {
			return true
		}
	}
	return false
}

func isPermanentOutboxError(err error) bool {
	if err == nil || isLanConnectionFailure(err) {
		return false
	}
	var mismatch *lanProtocolMismatchError
	if errors.As(err, &mismatch) {
		return false
	}
	var httpErr *lanHTTPError
	if errors.As(err, &httpErr) {
		if httpErr.StatusCode >= 500 ||
			httpErr.StatusCode == http.StatusTooManyRequests ||
			httpErr.StatusCode == http.StatusUpgradeRequired ||
			httpErr.StatusCode == http.StatusRequestTimeout {
			return false
		}
		return httpErr.StatusCode >= 400 && httpErr.StatusCode < 500
	}
	return false
}

func (m *lanManager) flushOutboxForProject(ctx context.Context, project string) {
	items, err := m.store.ListStagedOutbox(project)
	if err != nil || len(items) == 0 {
		return
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		route := "center"
		targetID := strings.TrimSpace(item.TargetID)
		resolved, err := m.ProxyRPC(ctx, project, team.Request{
			Op:         "resolve",
			Project:    item.Project,
			Platform:   item.SenderPlatform,
			Native:     item.SenderNative,
			Secret:     item.SenderSecret,
			ID:         item.RequestID,
			Digest:     sha256Hex(item.Text),
			Query:      targetID,
			Target:     item.Target,
			Ref:        item.Ref,
			TaskID:     item.TaskID,
			BypassTier: item.BypassTier,
		})
		if err != nil {
			if isPermanentOutboxError(err) {
				_ = m.store.MarkOutboxFailed(item.RequestID, err.Error())
				continue
			}
			return
		}
		if resolved.State == "REPLAY" && resolved.ID != "" {
			_ = m.store.MarkOutboxSubmitted(item.RequestID, resolved.ID)
			continue
		}
		if targetID != "" && resolved.Target != "" && resolved.Target != targetID {
			_ = m.store.MarkOutboxFailed(item.RequestID, "resolved target changed since offline staging")
			continue
		}
		if resolved.Route != "" {
			route = resolved.Route
		}
		if targetID == "" && resolved.Target != "" {
			targetID = resolved.Target
		}
		sendResp, err := m.ProxyRPC(ctx, project, team.Request{
			Op:         "send",
			Project:    item.Project,
			Platform:   item.SenderPlatform,
			Native:     item.SenderNative,
			Secret:     item.SenderSecret,
			ID:         item.RequestID,
			Target:     item.Target,
			Query:      targetID,
			Route:      route,
			Text:       item.Text,
			Ref:        item.Ref,
			TaskID:     item.TaskID,
			MsgType:    item.MsgType,
			Scope:      item.Scope,
			Acceptance: item.Acceptance,
			BypassTier: item.BypassTier,
		})
		if err != nil {
			if isPermanentOutboxError(err) {
				_ = m.store.MarkOutboxFailed(item.RequestID, err.Error())
				continue
			}
			return
		}
		_ = m.store.MarkOutboxSubmitted(item.RequestID, sendResp.ID)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextBackoff(cur time.Duration) time.Duration {
	cur *= 2
	if cur > 5*time.Second {
		return 5 * time.Second
	}
	return cur
}

func (m *lanManager) lanHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lan/projects", m.handleLANProjects)
	mux.HandleFunc("/v1/lan/attach", m.handleLANAttach)
	mux.HandleFunc("/v1/lan/rpc", m.handleLANRPC)
	mux.HandleFunc("/v1/lan/poll-dispatch", m.handleLANPollDispatch)
	mux.HandleFunc("/v1/lan/snapshot", m.handleLANSnapshot)
	mux.HandleFunc("/v1/lan/backup-pull", m.handleLANBackupPull)
	mux.HandleFunc("/v1/lan/migrate-pull", m.handleLANMigratePull)
	mux.HandleFunc("/v1/lan/agy-begin-challenge", m.handleLANAGYBeginChallenge)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeLANJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
			return
		}
		rawProto := strings.TrimSpace(r.Header.Get(lanProtocolHeader))
		remoteProto, err := strconv.Atoi(rawProto)
		if err != nil || remoteProto != lanProtocolVersion {
			if err != nil {
				remoteProto = 0
			}
			writeLANJSON(w, http.StatusUpgradeRequired, map[string]any{
				"error":          "upgrade_required",
				"local_version":  lanProtocolVersion,
				"remote_version": remoteProto,
			})
			return
		}
		if _, _, ok := lan.PeerMachineID(r); !ok {
			writeLANJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing or invalid peer certificate"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (m *lanManager) handleLANProjects(w http.ResponseWriter, r *http.Request) {
	peerID, _, _ := lan.PeerMachineID(r)
	projects, err := m.store.ListDiscoverableLanProjects(peerID)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeLANJSON(w, http.StatusOK, lanProjectsReply{Projects: projects})
}

func (m *lanManager) handleLANAttach(w http.ResponseWriter, r *http.Request) {
	peerID, peerSPKI, _ := lan.PeerMachineID(r)
	var req lanAttachRequest
	if err := decodeLANJSON(r, &req); err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	tokenHash := sha256Hex(strings.TrimSpace(req.JoinToken))
	_, cfg, err := m.store.AttachLanPeer(req.Project, peerID, req.MachineName, peerSPKI, tokenHash)
	if err != nil {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}
	cfg.TokenHash = ""
	writeLANJSON(w, http.StatusOK, lanAttachReply{ProjectConfig: cfg})
}

func (m *lanManager) handleLANRPC(w http.ResponseWriter, r *http.Request) {
	peerID, _, _ := lan.PeerMachineID(r)
	var req team.Request
	if err := decodeLANJSON(r, &req); err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if isHostOnlyOp(req.Op) {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "operation is restricted to host admin"})
		return
	}
	ok, err := m.store.CanMachineAccessProject(req.Project, peerID)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "machine is not authorized for this project"})
		return
	}
	req.MachineID = peerID
	if clean := sanitizeLanMachineName(req.MachineName); clean != "" {
		req.MachineName = clean
		_ = m.store.UpdateLanPeerMachineName(req.Project, peerID, clean)
	} else {
		_ = m.store.UpdateLanPeerMachineName(req.Project, peerID, "")
		if name := m.lookupPeerMachineName(req.Project, peerID); name != "" {
			req.MachineName = name
		} else {
			req.MachineName = ""
		}
	}
	if m.cb.localHandle == nil {
		writeLANJSON(w, http.StatusNotImplemented, map[string]any{"error": "local RPC handler unavailable"})
		return
	}
	resp, err := m.cb.localHandle(r.Context(), req)
	if err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if isLanMutatingOp(req.Op) {
		m.notifyRemoteWaiters()
	}
	writeLANJSON(w, http.StatusOK, resp)
}

func (m *lanManager) lookupPeerMachineName(project, machineID string) string {
	if peers, err := m.store.ListLanPeers(project); err == nil {
		for _, p := range peers {
			if strings.EqualFold(p.MachineID, machineID) && p.MachineName != "" {
				return p.MachineName
			}
		}
	}
	if ma, err := m.store.GetLanMachine(machineID); err == nil && ma.MachineName != "" {
		return ma.MachineName
	}
	return ""
}

func isLanMutatingOp(op string) bool {
	switch op {
	case "send", "join", "agy-join-now", "verify", "ack", "mail-ack-batch", "consume", "leave", "checkpoint",
		"handoff-brief", "session-rotate", "project-tier",
		"admin-group-notify", "admin-close-historical-unknown", "admin-project-tier":
		return true
	}
	if strings.HasPrefix(op, "task-") && op != "task-list" && op != "task-show" {
		return true
	}
	if strings.HasPrefix(op, "group-") && op != "group-list" {
		return true
	}
	if strings.HasPrefix(op, "admin-group-") || strings.HasPrefix(op, "admin-session-rotate-") {
		return true
	}
	if strings.HasPrefix(op, "takeover") || strings.HasPrefix(op, "profile") {
		return true
	}
	return false
}

func (m *lanManager) handleLANPollDispatch(w http.ResponseWriter, r *http.Request) {
	peerID, _, _ := lan.PeerMachineID(r)
	var req lanPollDispatchRequest
	if err := decodeLANJSON(r, &req); err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	ok, err := m.store.CanMachineAccessProject(req.Project, peerID)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "machine is not authorized for this project"})
		return
	}
	cleanName := sanitizeLanMachineName(req.MachineName)
	_ = m.store.UpdateLanPeerMachineName(req.Project, peerID, cleanName)
	timeoutMS := req.TimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = lanDefaultPollMS
	} else if timeoutMS > lanMaxPollTimeoutMS {
		timeoutMS = lanMaxPollTimeoutMS
	}

	knownSet := make(map[string]struct{}, len(req.KnownIDs))
	for _, kid := range req.KnownIDs {
		norm := strings.ToLower(strings.TrimSpace(kid))
		if norm != "" {
			knownSet[norm] = struct{}{}
		}
	}

	wakeCh := m.remoteWakeChan()
	pending, err := m.store.ListPendingDispatchesForMachine(req.Project, peerID, 32)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !hasNewPendingDispatch(pending, knownSet) && timeoutMS > 0 {
		timer := time.NewTimer(time.Duration(timeoutMS) * time.Millisecond)
		select {
		case <-wakeCh:
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			return
		}
		timer.Stop()
		pending, err = m.store.ListPendingDispatchesForMachine(req.Project, peerID, 32)
		if err != nil {
			writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	cfg, _ := m.store.GetLanProject(req.Project)
	writeLANJSON(w, http.StatusOK, lanPollDispatchReply{
		Pending:  pending,
		Version:  cfg.Version,
		LanEpoch: cfg.Epoch,
	})
}

func (m *lanManager) handleLANSnapshot(w http.ResponseWriter, r *http.Request) {
	peerID, _, _ := lan.PeerMachineID(r)
	var req lanSnapshotRequest
	if err := decodeLANJSON(r, &req); err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	ok, err := m.store.CanMachineAccessProject(req.Project, peerID)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "machine is not authorized for this project"})
		return
	}
	if m.cb.readLocalSnapshot == nil {
		writeLANJSON(w, http.StatusNotImplemented, map[string]any{"error": "snapshot reader unavailable"})
		return
	}
	cleanName := sanitizeLanMachineName(req.MachineName)
	_ = m.store.UpdateLanPeerMachineName(req.Project, peerID, cleanName)
	snap, err := m.cb.readLocalSnapshot(r.Context(), req.Project)
	if err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	centerID := ""
	if id := m.peekIdentity(); id != nil {
		centerID = id.MachineID
	}
	centerName := m.defaultMachineName()
	snapCopy := *snap
	snapCopy.CenterMachineID = centerID
	snapCopy.CenterMachineName = centerName
	if len(snapCopy.Members) > 0 {
		membersCopy := make([]team.DashboardMember, len(snapCopy.Members))
		copy(membersCopy, snapCopy.Members)
		for i := range membersCopy {
			if membersCopy[i].MachineID == "" {
				membersCopy[i].MachineID = centerID
				membersCopy[i].MachineName = centerName
			}
		}
		snapCopy.Members = membersCopy
	}
	writeLANJSON(w, http.StatusOK, &snapCopy)
}

func (m *lanManager) exportSnapshotWithBackfill(project string, retire bool) (team.ProjectSnapshot, error) {
	centerID := ""
	centerName := ""
	var centerPub []byte
	if id := m.peekIdentity(); id != nil {
		centerID = id.MachineID
		centerName = m.defaultMachineName()
		if len(id.SPKIDER) > 0 {
			centerPub = append([]byte(nil), id.SPKIDER...)
		}
	}
	snap, err := m.store.ExportProjectSnapshotForMachine(project, retire, centerID, centerName)
	if err != nil {
		return team.ProjectSnapshot{}, err
	}
	if len(centerPub) > 0 {
		snap.CenterPublicKey = centerPub
	}
	return snap, nil
}

func (m *lanManager) lookupCachedMigratedSnapshot(project, peerID string) (team.ProjectSnapshot, bool) {
	now := m.now()
	m.migMu.Lock()
	defer m.migMu.Unlock()
	for k, v := range m.migratedSnapshots {
		if !now.Before(v.expiresAt) {
			delete(m.migratedSnapshots, k)
		}
	}
	entry, ok := m.migratedSnapshots[project]
	if !ok || !strings.EqualFold(entry.targetPeerID, peerID) {
		return team.ProjectSnapshot{}, false
	}
	return entry.snap, true
}

func (m *lanManager) cacheMigratedSnapshot(project, peerID string, snap team.ProjectSnapshot) {
	now := m.now()
	m.migMu.Lock()
	defer m.migMu.Unlock()
	for k, v := range m.migratedSnapshots {
		if !now.Before(v.expiresAt) {
			delete(m.migratedSnapshots, k)
		}
	}
	m.migratedSnapshots[project] = migratedSnapshotCache{
		targetPeerID: peerID,
		snap:         snap,
		expiresAt:    now.Add(lanMigratedCacheTTL),
	}
}

func (m *lanManager) handleLANBackupPull(w http.ResponseWriter, r *http.Request) {
	peerID, _, _ := lan.PeerMachineID(r)
	var req lanBackupPullRequest
	if err := decodeLANJSON(r, &req); err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	ok, err := m.store.CanMachineAccessProject(req.Project, peerID)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "machine is not authorized for this project"})
		return
	}
	cfg, err := m.store.GetLanProject(req.Project)
	if err != nil {
		writeLANJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	rev, err := m.store.ProjectDataRevision(req.Project)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if req.SinceDataRev != "" && req.SinceDataRev == rev && req.SinceLanEpoch == cfg.Epoch {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	snap, err := m.exportSnapshotWithBackfill(req.Project, false)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	// Never leak center join token hash to standby backups.
	snap.Project.LanTokenHash = ""
	w.Header().Set(lanDataRevHeader, rev)
	writeLANJSON(w, http.StatusOK, snap)
}

func (m *lanManager) handleLANMigratePull(w http.ResponseWriter, r *http.Request) {
	peerID, _, _ := lan.PeerMachineID(r)
	var req lanMigratePullRequest
	if err := decodeLANJSON(r, &req); err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	// Allow idempotent re-download by the exact same approved peer within TTL.
	if cachedSnap, ok := m.lookupCachedMigratedSnapshot(req.Project, peerID); ok {
		writeLANJSON(w, http.StatusOK, cachedSnap)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	ok, err := m.store.CanMachineAccessProject(req.Project, peerID)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "machine is not authorized for this project"})
		return
	}
	cfg, err := m.store.GetLanProject(req.Project)
	if err != nil {
		writeLANJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if m.cb.confirmMigrate == nil {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "migration confirmation is not configured"})
		return
	}
	if err := m.cb.confirmMigrate(cfg.Name, sanitizeLanMachineName(req.TargetMachineName), peerID); err != nil {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}
	if r.Context().Err() != nil {
		// Caller disconnected during confirmation; abort without retiring.
		return
	}
	snap, err := m.exportSnapshotWithBackfill(req.Project, true)
	if err != nil {
		writeLANJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	m.cacheMigratedSnapshot(req.Project, peerID, snap)
	writeLANJSON(w, http.StatusOK, snap)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	// Stop listener and withdraw announcement only after response has been written
	// and flushed so we never abort the snapshot payload mid-body.
	locator := cfg.Locator
	go func() {
		m.withdrawSharedProject(context.Background(), locator)
		m.stopListenerIfIdle()
		m.wakeSync()
	}()
}

func (m *lanManager) handleLANAGYBeginChallenge(w http.ResponseWriter, r *http.Request) {
	peerID, _, _ := lan.PeerMachineID(r)
	var req lanAGYBeginChallengeRequest
	if err := decodeLANJSON(r, &req); err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	ok, err := m.store.CanMachineAccessProject(req.Project, peerID)
	if err != nil {
		writeLANJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"error": "machine is not authorized for this project"})
		return
	}
	pointer, err := m.store.BeginAGYChallengeForMachine(req.Project, req.MemberID, peerID)
	if err != nil {
		writeLANJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeLANJSON(w, http.StatusOK, lanAGYBeginChallengeReply{Pointer: pointer})
}

func (m *lanManager) BeginRemoteAGYChallenge(ctx context.Context, project, memberID string) (string, error) {
	rp, err := m.store.GetRemoteProject(project)
	if err != nil {
		return "", err
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return "", err
	}
	var reply lanAGYBeginChallengeReply
	req := lanAGYBeginChallengeRequest{Project: rp.Project, MemberID: memberID}
	if err := m.callRemoteWithRetry(ctx, id, rp, "/v1/lan/agy-begin-challenge", req, lanRPCTimeout, &reply); err != nil {
		return "", err
	}
	if reply.Pointer == "" {
		return "", errors.New("center returned empty Antigravity challenge pointer")
	}
	return reply.Pointer, nil
}

func (m *lanManager) FetchRemoteSnapshot(ctx context.Context, project string) (*team.DashboardProject, error) {
	rp, err := m.store.GetRemoteProject(project)
	if err != nil {
		rp, err = m.store.FindRemoteProjectByNameOrID(project)
		if err != nil {
			return nil, err
		}
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return nil, err
	}
	var snap team.DashboardProject
	if err := m.callRemoteWithRetry(ctx, id, rp, "/v1/lan/snapshot", lanSnapshotRequest{Project: rp.Project, MachineName: m.defaultMachineName()}, lanRPCTimeout, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (m *lanManager) ProxyRPC(ctx context.Context, project string, req team.Request) (team.Response, error) {
	rp, err := m.store.GetRemoteProject(project)
	if err != nil {
		rp, err = m.store.FindRemoteProjectByNameOrID(project)
		if err != nil {
			return team.Response{}, err
		}
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return team.Response{}, err
	}
	req.Project = rp.Project
	req.MachineName = m.defaultMachineName()
	var resp team.Response
	if err := m.callRemoteWithRetry(ctx, id, rp, "/v1/lan/rpc", req, lanRPCTimeout, &resp); err != nil {
		return team.Response{}, err
	}
	return resp, nil
}

func (m *lanManager) candidateAddrs(rp team.RemoteProject) []string {
	seen := make(map[string]struct{}, len(rp.CenterAddrs)+1)
	out := make([]string, 0, len(rp.CenterAddrs)+1)
	add := func(a string) {
		a = strings.TrimSpace(a)
		if a == "" {
			return
		}
		if _, dup := seen[a]; dup {
			return
		}
		seen[a] = struct{}{}
		out = append(out, a)
	}
	for _, a := range rp.CenterAddrs {
		add(a)
	}
	if ma, err := m.store.GetLanMachine(rp.CenterPin); err == nil && ma.IP != "" && ma.Port > 0 && ma.State == "ACTIVE" {
		add(net.JoinHostPort(ma.IP, strconv.Itoa(ma.Port)))
	}
	return out
}

func (m *lanManager) refreshRemoteProjectAddrOnce(ctx context.Context, id *lan.Identity, rp team.RemoteProject, persist bool) (string, error) {
	dirURL := strings.TrimSpace(rp.DirectoryURL)
	if dirURL == "" {
		dirURL = m.localDirectoryURL()
	}
	if dirURL == "" {
		return "", errors.New("directory is not configured")
	}
	client, err := directory.NewClient(dirURL, lanDirTimeout)
	if err != nil {
		return "", err
	}
	defer client.Close()
	if strings.TrimSpace(rp.Locator) != "" && strings.TrimSpace(rp.CenterPin) != "" {
		ann, err := client.Lookup(ctx, directory.KeyFor(strings.TrimSpace(rp.Locator)), strings.ToLower(strings.TrimSpace(rp.CenterPin)), lanLoopbackMode())
		if err == nil && ann.IP != "" && ann.Port > 0 {
			freshAddr := net.JoinHostPort(ann.IP, strconv.Itoa(ann.Port))
			if persist && rp.Project != "" {
				_ = m.store.UpdateRemoteProjectStatus(rp.Project, mergeAddrFront(rp.CenterAddrs, freshAddr), 0, 0, "")
			}
			return freshAddr, nil
		}
		// Rolling-upgrade fallback: if center hasn't upgraded to /v1/publish yet and
		// this node still has legacy lan_team_config, fall back once to /v1/machines/list.
		if cfg, ok, cErr := m.store.GetLanTeamConfig(); cErr == nil && ok && cfg.TeamKey != "" {
			if rErr := m.refreshMachines(ctx, client, id, cfg.TeamKey, m.now(), lanLoopbackMode()); rErr == nil {
				if ma, mErr := m.store.GetLanMachine(rp.CenterPin); mErr == nil && ma.IP != "" && ma.Port > 0 && ma.State == "ACTIVE" {
					freshAddr := net.JoinHostPort(ma.IP, strconv.Itoa(ma.Port))
					if persist && rp.Project != "" {
						_ = m.store.UpdateRemoteProjectStatus(rp.Project, mergeAddrFront(rp.CenterAddrs, freshAddr), 0, 0, "")
					}
					return freshAddr, nil
				}
			}
		}
		return "", err
	}
	// No locator available; try legacy fallback if configured.
	if cfg, ok, cErr := m.store.GetLanTeamConfig(); cErr == nil && ok && cfg.TeamKey != "" {
		if rErr := m.refreshMachines(ctx, client, id, cfg.TeamKey, m.now(), lanLoopbackMode()); rErr == nil {
			if ma, mErr := m.store.GetLanMachine(rp.CenterPin); mErr == nil && ma.IP != "" && ma.Port > 0 && ma.State == "ACTIVE" {
				return net.JoinHostPort(ma.IP, strconv.Itoa(ma.Port)), nil
			}
		}
	}
	return "", errors.New("missing project locator for directory lookup")
}

func (m *lanManager) callRemoteWithRetry(ctx context.Context, id *lan.Identity, rp team.RemoteProject, path string, reqBody any, timeout time.Duration, out any) error {
	return m.callRemoteWithRetryLimit(ctx, id, rp, path, reqBody, timeout, lanMaxBodyBytes, out)
}

func (m *lanManager) shouldUpdateRemoteConnected(rp team.RemoteProject, activeAddr string, nowUnix int64) bool {
	if rp.LastError != "" {
		return true
	}
	if len(rp.CenterAddrs) == 0 || rp.CenterAddrs[0] != activeAddr {
		return true
	}
	return nowUnix-rp.LastConnectedAt >= 90
}

func (m *lanManager) callRemoteWithRetryLimit(ctx context.Context, id *lan.Identity, rp team.RemoteProject, path string, reqBody any, timeout time.Duration, maxBytes int64, out any) error {
	addrs := m.candidateAddrs(rp)
	var lastErr error
	for _, addr := range addrs {
		_, _, err := m.doLANJSONStatusLimitHeaders(ctx, id, rp.CenterPin, addr, path, reqBody, timeout, maxBytes, out)
		if err == nil {
			nowUnix := m.now().Unix()
			if m.shouldUpdateRemoteConnected(rp, addr, nowUnix) {
				_ = m.store.UpdateRemoteProjectStatus(rp.Project, mergeAddrFront(rp.CenterAddrs, addr), 0, nowUnix, "")
			}
			return nil
		}
		lastErr = err
		if !isLanConnectionFailure(err) {
			return err
		}
	}
	if len(addrs) == 0 || isLanConnectionFailure(lastErr) {
		if freshAddr, err := m.refreshRemoteProjectAddrOnce(ctx, id, rp, true); err == nil {
			retryAddrs := mergeAddrFront(m.candidateAddrs(rp), freshAddr)
			for _, addr := range retryAddrs {
				_, _, err := m.doLANJSONStatusLimitHeaders(ctx, id, rp.CenterPin, addr, path, reqBody, timeout, maxBytes, out)
				if err == nil {
					nowUnix := m.now().Unix()
					if m.shouldUpdateRemoteConnected(rp, addr, nowUnix) {
						_ = m.store.UpdateRemoteProjectStatus(rp.Project, mergeAddrFront(rp.CenterAddrs, addr), 0, nowUnix, "")
					}
					return nil
				}
				lastErr = err
				if !isLanConnectionFailure(err) {
					return err
				}
			}
		}
	}
	if lastErr == nil {
		return errors.New("no center address available for remote project")
	}
	return lastErr
}

func (m *lanManager) doLANJSON(ctx context.Context, id *lan.Identity, centerPin, addr, path string, reqBody any, timeout time.Duration, out any) error {
	status, err := m.doLANJSONStatus(ctx, id, centerPin, addr, path, reqBody, timeout, out)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent {
		return nil
	}
	return nil
}

func (m *lanManager) doLANJSONStatus(ctx context.Context, id *lan.Identity, centerPin, addr, path string, reqBody any, timeout time.Duration, out any) (int, error) {
	status, _, err := m.doLANJSONStatusLimitHeaders(ctx, id, centerPin, addr, path, reqBody, timeout, lanMaxBodyBytes, out)
	return status, err
}

func (m *lanManager) doLANJSONStatusLimitHeaders(ctx context.Context, id *lan.Identity, centerPin, addr, path string, reqBody any, timeout time.Duration, maxBytes int64, out any) (int, http.Header, error) {
	if maxBytes <= 0 {
		maxBytes = lanMaxBodyBytes
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return 0, nil, err
	}
	hc := m.httpClientFor(id, centerPin, timeout)
	endpoint := "https://" + addr + path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(lanProtocolHeader, strconv.Itoa(lanProtocolVersion))

	resp, err := hc.Do(httpReq)
	if err != nil {
		return 0, nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBytes))
		_ = resp.Body.Close()
	}()

	headers := resp.Header.Clone()
	if resp.StatusCode == http.StatusNoContent {
		return resp.StatusCode, headers, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return resp.StatusCode, headers, err
	}
	if int64(len(raw)) > maxBytes {
		return resp.StatusCode, headers, errors.New("LAN response exceeds size limit")
	}
	if resp.StatusCode == http.StatusUpgradeRequired {
		var mismatch struct {
			LocalVersion  int `json:"local_version"`
			RemoteVersion int `json:"remote_version"`
		}
		_ = json.Unmarshal(raw, &mismatch)
		return resp.StatusCode, headers, &lanProtocolMismatchError{
			LocalVersion:  lanProtocolVersion,
			RemoteVersion: mismatch.LocalVersion,
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errEnv struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errEnv)
		return resp.StatusCode, headers, &lanHTTPError{StatusCode: resp.StatusCode, Message: errEnv.Error}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, headers, err
		}
	}
	return resp.StatusCode, headers, nil
}

func (m *lanManager) backupRevFilePath(project string) (string, error) {
	p := strings.TrimSpace(project)
	if p == "" || strings.ContainsAny(p, `/\`) || strings.Contains(p, "..") {
		return "", errors.New("invalid project id for backup rev path")
	}
	return filepath.Join(m.home, lanBackupsDirName, p+".rev"), nil
}

func (m *lanManager) getBackupDataRev(project string) string {
	m.revMu.Lock()
	rev := m.backupRevs[project]
	m.revMu.Unlock()
	if rev != "" {
		return rev
	}
	path, err := m.backupRevFilePath(project)
	if err != nil {
		return ""
	}
	data, err := readTeamLanSafeFile(path, 256)
	if err != nil {
		return ""
	}
	rev = strings.TrimSpace(string(data))
	if rev != "" {
		m.revMu.Lock()
		m.backupRevs[project] = rev
		m.revMu.Unlock()
	}
	return rev
}

func (m *lanManager) setBackupDataRev(project, rev string) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return
	}
	m.revMu.Lock()
	m.backupRevs[project] = rev
	m.revMu.Unlock()
	path, err := m.backupRevFilePath(project)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".lan-rev-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if _, err := f.WriteString(rev + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	_ = os.Rename(tmp, path)
}

func (m *lanManager) pullBackupOnce(ctx context.Context, project string) (string, error) {
	rp, err := m.store.GetRemoteProject(project)
	if err != nil {
		_ = m.store.RecordBackupResult(project, 0, 0, 0, "", err.Error())
		return "", err
	}
	id, err := m.ensureIdentity()
	if err != nil {
		_ = m.store.RecordBackupResult(project, 0, 0, 0, "", err.Error())
		return "", err
	}
	st, _, _ := m.store.GetBackupState(project)
	req := lanBackupPullRequest{
		Project:       rp.Project,
		SinceVersion:  st.LastVersion,
		SinceLanEpoch: st.LastLanEpoch,
		SinceDataRev:  m.getBackupDataRev(rp.Project),
	}

	var snap team.ProjectSnapshot
	var status int
	var headers http.Header
	var lastErr error
	addrs := m.candidateAddrs(rp)
	tryAddrs := func(list []string) bool {
		for _, addr := range list {
			stCode, hdrs, err := m.doLANJSONStatusLimitHeaders(ctx, id, rp.CenterPin, addr, "/v1/lan/backup-pull", req, lanBackupHTTPTimeout, lanMaxSnapshotBytes, &snap)
			if err == nil {
				status = stCode
				headers = hdrs
				lastErr = nil
				return true
			}
			lastErr = err
			if !isLanConnectionFailure(err) {
				return true
			}
		}
		return false
	}
	if !tryAddrs(addrs) {
		if freshAddr, err := m.refreshRemoteProjectAddrOnce(ctx, id, rp, true); err == nil {
			tryAddrs(mergeAddrFront(m.candidateAddrs(rp), freshAddr))
		}
	}
	if lastErr != nil {
		_ = m.store.RecordBackupResult(rp.Project, 0, 0, 0, "", lastErr.Error())
		return "", lastErr
	}
	nowUnix := m.now().Unix()
	if status == http.StatusNoContent {
		_ = m.store.RecordBackupResult(rp.Project, st.LastVersion, st.LastLanEpoch, nowUnix, st.SnapshotPath, "")
		return st.SnapshotPath, nil
	}
	path, err := m.backupFilePath(rp.Project)
	if err != nil {
		_ = m.store.RecordBackupResult(rp.Project, 0, 0, 0, "", err.Error())
		return "", err
	}
	if err := writeJSONAtomic(path, snap, 0o600); err != nil {
		_ = m.store.RecordBackupResult(rp.Project, 0, 0, 0, "", err.Error())
		return "", err
	}
	if rev := strings.TrimSpace(headers.Get(lanDataRevHeader)); rev != "" {
		m.setBackupDataRev(rp.Project, rev)
	}
	_ = m.store.RecordBackupResult(rp.Project, snap.Project.Version, snap.LanEpoch, nowUnix, path, "")
	return path, nil
}

func (m *lanManager) backupFilePath(project string) (string, error) {
	p := strings.TrimSpace(project)
	if p == "" || strings.ContainsAny(p, `/\`) || strings.Contains(p, "..") {
		return "", errors.New("invalid project id for backup path")
	}
	return filepath.Join(m.home, lanBackupsDirName, p+".snapshot.json"), nil
}

func (m *lanManager) HandleLocalOp(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	switch req.Op {
	case "status":
		return m.opStatus()
	case "remote-snapshot":
		snap, err := m.FetchRemoteSnapshot(ctx, req.Project)
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		return lanLocalResponse{
			OK:                    true,
			RemoteProjectSnapshot: snap,
			LanProtocolVersion:    lanProtocolVersion,
		}
	case "team-init", "register", "rotate-team-code", "unregister", "allowlist":
		return lanLocalResponse{Error: "新版已移除团队码（agt1:）、自动发现与白名单机制。请使用中心注册服务器设置（set-directory）与项目托管机生成的 agl1: 项目邀请码（share / revoke-invite / attach）。"}
	case "rename-machine":
		return m.opRenameMachine(ctx, req)
	case "set-directory":
		return m.opSetDirectory(ctx, req)
	case "share":
		return m.opShare(ctx, req)
	case "revoke-invite":
		return m.opRevokeInvite(req)
	case "unshare":
		return m.opUnshare(ctx, req)
	case "attach":
		return m.opAttach(ctx, req)
	case "detach":
		return m.opDetach(req)
	case "backup":
		return m.opBackup(ctx, req)
	case "migrate":
		return m.opMigrate(ctx, req)
	case "export":
		return m.opExport(req)
	case "import":
		return m.opImport(req)
	case "revoke-machine":
		return m.opRevokeMachine(req)
	default:
		return lanLocalResponse{Error: fmt.Sprintf("unsupported LAN op %q", req.Op)}
	}
}

func (m *lanManager) opStatus() lanLocalResponse {
	resp := lanLocalResponse{
		OK:                  true,
		MachineName:         m.defaultMachineName(),
		ListenAddr:          m.listenAddr(),
		DirectoryURL:        m.localDirectoryURL(),
		PackageDirectoryURL: m.packageRegistryURL(),
		LanProtocolVersion:  lanProtocolVersion,
	}
	if id := m.peekIdentity(); id != nil {
		resp.MachineID = id.MachineID
	}
	if shared, err := m.store.ListLanSharedProjects(); err == nil {
		for i := range shared {
			shared[i].HasJoinToken = shared[i].TokenHash != ""
			shared[i].TokenHash = ""
			if peers, pErr := m.store.ListLanPeers(shared[i].Project); pErr == nil && len(peers) > 0 {
				for j := range peers {
					peers[j].PublicKey = nil
				}
				shared[i].Peers = peers
			}
		}
		resp.SharedProjects = shared
	}
	if remote, err := m.store.ListRemoteProjects(); err == nil {
		for i := range remote {
			remote[i].JoinToken = ""
		}
		resp.RemoteProjects = remote
	}
	if outbox, err := m.store.ListStagedOutbox(""); err == nil {
		for i := range outbox {
			outbox[i].SenderSecret = ""
			outbox[i].Text = ""
		}
		resp.StagedOutbox = outbox
		resp.StagedOutboxCount = len(outbox)
	}
	if backups, err := m.store.ListAllBackups(); err == nil {
		resp.Backups = backups
	}
	return resp
}

func (m *lanManager) opTeamInit(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	teamName := strings.TrimSpace(req.Name)
	if teamName == "" {
		teamName = "AgentLink Team"
	}
	dirURL := strings.TrimSpace(req.DirectoryURL)
	if dirURL != "" {
		if err := directory.ValidateBaseURL(dirURL); err != nil {
			return lanLocalResponse{Error: "中心注册服务器地址格式无效：" + err.Error()}
		}
	}
	secret, err := lan.GenerateTeamSecret()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	code, err := lan.EncodeTeamCode(lan.TeamCode{
		Version:      lan.TeamCodeVersion,
		TeamName:     teamName,
		TeamSecret:   secret,
		DirectoryURL: dirURL,
	})
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	teamKey := directory.TeamKeyFor(secret)
	machineName := sanitizeLanMachineName(req.MachineName)
	if machineName == "" {
		machineName = m.defaultMachineName()
	} else {
		_, _ = m.store.SaveLocalMachineName(machineName, id.MachineID)
	}
	cfg := team.LanTeamConfig{
		TeamName:     teamName,
		TeamKey:      teamKey,
		TeamSecret:   secret,
		DirectoryURL: dirURL,
		MachineName:  machineName,
		LanPort:      m.listenPort(),
	}
	if cfg.LanPort <= 0 {
		cfg.LanPort = 46172
	}
	if err := m.store.SaveLanTeamConfig(cfg); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	var warning string
	if dirURL != "" {
		if err := m.registerAndDiscover(ctx, cfg); err != nil {
			warning = "已创建团队并保存中心注册服务器地址，但暂无法连接注册服务器，后台将自动重试。"
		} else {
			if refreshed, ok, err := m.store.GetLanTeamConfig(); err == nil && ok {
				cfg = refreshed
			}
			if inviteToken, genErr := lan.GenerateTeamSecret(); genErr == nil {
				if client, cErr := directory.NewClient(dirURL, lanDirTimeout); cErr == nil {
					inviteHash := directory.InviteHashFor(cfg.TeamKey, inviteToken)
					if rotReq, sErr := directory.SignRotateInvite(id.PrivKey, cfg.TeamKey, inviteHash, 1, []string{id.MachineID}, m.now()); sErr == nil {
						if rErr := client.RotateInvite(ctx, rotReq); rErr == nil {
							if updated, uErr := m.store.UpdateLanTeamInvite(inviteToken, 1); uErr == nil {
								cfg = updated
								if enc, eErr := lan.EncodeTeamCode(lan.TeamCode{
									Version:      lan.TeamCodeVersion,
									TeamName:     cfg.TeamName,
									TeamSecret:   cfg.TeamSecret,
									InviteToken:  cfg.InviteToken,
									DirectoryURL: cfg.DirectoryURL,
								}); eErr == nil {
									code = enc
								}
							}
						}
					}
					client.Close()
				}
			}
		}
	}
	m.wakeSync()
	resp := lanLocalResponse{
		OK:                 true,
		Registered:         true,
		Warning:            warning,
		MachineID:          id.MachineID,
		MachineName:        machineName,
		TeamCode:           code,
		TeamConfig:         redactTeamConfig(cfg),
		LanProtocolVersion: lanProtocolVersion,
	}
	if machines, err := m.store.ListLanMachines(); err == nil {
		resp.TeamMachines = machines
	}
	return resp
}

func (m *lanManager) notifyRemoteCentersMachineName(ctx context.Context, machineName string) {
	id := m.peekIdentity()
	if id == nil {
		return
	}
	remotes, err := m.store.ListRemoteProjects()
	if err != nil || len(remotes) == 0 {
		return
	}
	for _, rp := range remotes {
		pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		var reply lanPollDispatchReply
		_ = m.callRemoteWithRetry(pCtx, id, rp, "/v1/lan/poll-dispatch", lanPollDispatchRequest{
			Project:     rp.Project,
			TimeoutMS:   1,
			MachineName: machineName,
		}, 2*time.Second, &reply)
		cancel()
	}
}

func (m *lanManager) opRenameMachine(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	raw := req.MachineName
	if strings.TrimSpace(raw) == "" {
		raw = req.Name
	}
	clean := sanitizeLanMachineName(raw)
	if clean == "" {
		return lanLocalResponse{Error: "机器名称不能为空（且不能仅含控制字符）。"}
	}
	localID := ""
	if id := m.peekIdentity(); id != nil {
		localID = id.MachineID
	}
	saved, err := m.store.SaveLocalMachineName(clean, localID)
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	m.notifyRemoteCentersMachineName(ctx, saved)
	m.wakeSync()
	return lanLocalResponse{
		OK:                 true,
		MachineID:          localID,
		MachineName:        saved,
		DirectoryURL:       m.localDirectoryURL(),
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) opSetDirectory(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	dirURL := strings.TrimSpace(req.DirectoryURL)
	if req.FromPackage {
		pkgURL := m.packageRegistryURL()
		if pkgURL == "" {
			return lanLocalResponse{Error: "未在安装包目录检测到有效的 registry-server.txt，请手动输入中心注册服务器地址。"}
		}
		dirURL = pkgURL
	}
	if dirURL != "" {
		if err := directory.ValidateBaseURL(dirURL); err != nil {
			return lanLocalResponse{Error: "中心注册服务器地址格式无效：" + err.Error()}
		}
	}
	saved, err := m.store.SaveLocalDirectoryURL(dirURL)
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	var warning string
	if saved != "" {
		if shared, sErr := m.store.ListLanSharedProjects(); sErr == nil && len(shared) > 0 {
			if m.listenPort() > 0 {
				if err := m.publishSharedProjects(ctx, saved, shared); err != nil {
					warning = "已保存中心注册服务器地址，但暂无法发布共享项目地址到服务器，后台将自动重试。"
				}
			}
		}
	}
	m.wakeSync()
	localID := ""
	if id := m.peekIdentity(); id != nil {
		localID = id.MachineID
	}
	return lanLocalResponse{
		OK:                 true,
		Warning:            warning,
		MachineID:          localID,
		MachineName:        m.defaultMachineName(),
		DirectoryURL:       saved,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func redactTeamConfig(cfg team.LanTeamConfig) *team.LanTeamConfig {
	redacted := cfg
	redacted.TeamSecret = ""
	redacted.InviteToken = ""
	return &redacted
}

func (m *lanManager) collectKeepMembers(selfMachineID string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, 16)
	add := func(raw string) {
		mid := strings.ToLower(strings.TrimSpace(raw))
		if len(mid) != 64 || len(out) >= 64 {
			return
		}
		if _, exists := seen[mid]; exists {
			return
		}
		seen[mid] = struct{}{}
		out = append(out, mid)
	}
	add(selfMachineID)
	if machines, err := m.store.ListLanMachines(); err == nil {
		for _, ma := range machines {
			if strings.EqualFold(ma.State, "ACTIVE") {
				add(ma.MachineID)
			}
		}
	}
	if shared, err := m.store.ListLanSharedProjects(); err == nil {
		for _, sp := range shared {
			if peers, err := m.store.ListLanPeers(sp.Project); err == nil {
				for _, peer := range peers {
					if strings.EqualFold(peer.State, "ACTIVE") {
						add(peer.MachineID)
					}
				}
			}
		}
	}
	return out
}

func (m *lanManager) opRotateTeamCode(ctx context.Context, _ lanLocalRequest) lanLocalResponse {
	cfg, ok, err := m.store.GetLanTeamConfig()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if !ok {
		return lanLocalResponse{Error: "本机尚未加入或创建团队，请先创建团队或粘贴团队码注册。"}
	}
	if strings.TrimSpace(cfg.DirectoryURL) == "" {
		return lanLocalResponse{Error: "当前未配置中心注册服务器，无法在服务端更换团队码；如需轮换单项目直连加入码请使用项目「轮换并复制加入码」。"}
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	client, err := directory.NewClient(cfg.DirectoryURL, lanDirTimeout)
	if err != nil {
		return lanLocalResponse{Error: "中心注册服务器地址无效：" + err.Error()}
	}
	defer client.Close()
	if cfg.InviteEpoch == 0 {
		port := m.listenPort()
		if ip, ipErr := m.detectAnnouncementIPFor(port, cfg.DirectoryURL); ipErr == nil {
			if ann, sErr := directory.SignMachine(id.PrivKey, cfg.TeamKey, m.defaultMachineName(), ip, port, m.now(), false, lanLoopbackMode()); sErr == nil {
				_ = client.RegisterMachineWithInvite(ctx, ann, cfg.InviteToken)
			}
		}
	}
	inviteToken, err := lan.GenerateTeamSecret()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	nextEpoch := cfg.InviteEpoch + 1
	if nextEpoch < 1 {
		nextEpoch = 1
	}
	inviteHash := directory.InviteHashFor(cfg.TeamKey, inviteToken)
	keepMembers := m.collectKeepMembers(id.MachineID)
	rotateReq, err := directory.SignRotateInvite(id.PrivKey, cfg.TeamKey, inviteHash, nextEpoch, keepMembers, m.now())
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if err := client.RotateInvite(ctx, rotateReq); err != nil {
		switch {
		case errors.Is(err, directory.ErrNotFound):
			return lanLocalResponse{Error: "中心注册服务器尚未升级支持更换团队码（HTTP 404），请先升级服务器上的 agentlink-registry 后重试。"}
		case errors.Is(err, directory.ErrForbidden):
			return lanLocalResponse{Error: "仅团队管理员机器（建队或首次轮换机器）有权更换团队码。"}
		default:
			return lanLocalResponse{Error: "无法连接中心注册服务器完成团队码轮换，现有团队码保持不变：" + teamLanFriendlyError(err)}
		}
	}
	updated, err := m.store.UpdateLanTeamInvite(inviteToken, nextEpoch)
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	code, err := lan.EncodeTeamCode(lan.TeamCode{
		Version:      lan.TeamCodeVersion,
		TeamName:     updated.TeamName,
		TeamSecret:   updated.TeamSecret,
		InviteToken:  updated.InviteToken,
		DirectoryURL: updated.DirectoryURL,
	})
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	m.wakeSync()
	resp := lanLocalResponse{
		OK:                 true,
		Registered:         true,
		MachineID:          id.MachineID,
		MachineName:        m.defaultMachineName(),
		TeamCode:           code,
		TeamConfig:         redactTeamConfig(updated),
		LanProtocolVersion: lanProtocolVersion,
	}
	if machines, err := m.store.ListLanMachines(); err == nil {
		resp.TeamMachines = machines
	}
	return resp
}

func (m *lanManager) opRegister(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	rawCode := strings.TrimSpace(req.Code)
	if rawCode == "" && strings.TrimSpace(req.FilePath) != "" {
		data, err := readTeamLanSafeFile(strings.TrimSpace(req.FilePath), teamLanMaxCodeBytes)
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		rawCode = string(data)
	}
	if rawCode == "" && req.FromPackage {
		exe, err := os.Executable()
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		data, err := readTeamLanSafeFile(filepath.Join(filepath.Dir(exe), lanTeamFileName), teamLanMaxCodeBytes)
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		rawCode = string(data)
	}
	tc, err := lan.DecodeTeamCode(rawCode)
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	rawName := strings.TrimSpace(req.MachineName)
	if rawName == "" {
		rawName = strings.TrimSpace(req.Name)
	}
	machineName := sanitizeLanMachineName(rawName)
	if machineName == "" {
		machineName = m.defaultMachineName()
	}
	prevCfg, hadPrev, _ := m.store.GetLanTeamConfig()
	cfg := team.LanTeamConfig{
		TeamName:     tc.TeamName,
		TeamKey:      directory.TeamKeyFor(tc.TeamSecret),
		TeamSecret:   tc.TeamSecret,
		InviteToken:  tc.InviteToken,
		InviteEpoch:  0,
		DirectoryURL: tc.DirectoryURL,
		MachineName:  machineName,
		LanPort:      m.listenPort(),
	}
	if cfg.LanPort <= 0 {
		cfg.LanPort = 46172
	}
	if err := m.store.SaveLanTeamConfig(cfg); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if rawName != "" {
		_, _ = m.store.SaveLocalMachineName(machineName, id.MachineID)
	}
	var warning string
	if cfg.DirectoryURL != "" {
		if err := m.registerAndDiscover(ctx, cfg); err != nil {
			if errors.Is(err, directory.ErrForbidden) {
				if hadPrev {
					_ = m.store.SaveLanTeamConfig(prevCfg)
				} else {
					_ = m.store.ClearLanTeamConfig()
				}
				return lanLocalResponse{Error: "该团队码已失效或已被更换，请联系团队管理员获取最新团队码后重试。"}
			}
			warning = "已保存本机团队配置，但暂无法连接注册服务器，后台将自动重试注册。"
		} else if refreshed, ok, err := m.store.GetLanTeamConfig(); err == nil && ok {
			cfg = refreshed
		}
	}
	m.wakeSync()
	resp := lanLocalResponse{
		OK:                 true,
		Registered:         true,
		Warning:            warning,
		MachineID:          id.MachineID,
		MachineName:        machineName,
		TeamConfig:         redactTeamConfig(cfg),
		LanProtocolVersion: lanProtocolVersion,
	}
	if machines, err := m.store.ListLanMachines(); err == nil {
		resp.TeamMachines = machines
	}
	return resp
}

func (m *lanManager) opUnregister(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	if !req.Force {
		if shared, err := m.store.ListLanSharedProjects(); err == nil {
			activeShared := 0
			for _, sp := range shared {
				if sp.Enabled && !sp.Retired {
					activeShared++
				}
			}
			if activeShared > 0 {
				return lanLocalResponse{Error: fmt.Sprintf("当前本机仍有 %d 个正在共享的中心项目，请先停止共享后再注销（避免误断队友连接；如确认强制退出可加 --force）。", activeShared)}
			}
		}
		if outbox, err := m.store.ListStagedOutbox(""); err == nil {
			stagedCount := 0
			for _, o := range outbox {
				if strings.EqualFold(o.State, "STAGED") {
					stagedCount++
				}
			}
			if stagedCount > 0 {
				return lanLocalResponse{Error: fmt.Sprintf("当前本机仍有 %d 条待补交的跨机暂存消息，请先恢复连接完成补交后再注销（如确认强制退出可加 --force）。", stagedCount)}
			}
		}
	}
	if cfg, ok, err := m.store.GetLanTeamConfig(); err == nil && ok && cfg.DirectoryURL != "" {
		if id := m.peekIdentity(); id != nil {
			if client, err := directory.NewClient(cfg.DirectoryURL, lanDirTimeout); err == nil {
				defer client.Close()
				if ann, err := directory.SignMachine(id.PrivKey, cfg.TeamKey, m.defaultMachineName(), "", 0, m.now(), true, lanLoopbackMode()); err == nil {
					_ = client.RegisterMachine(ctx, ann)
				}
			}
		}
	}
	if err := m.store.ClearLanTeamConfig(); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	m.wakeSync()
	return lanLocalResponse{
		OK:                 true,
		Registered:         false,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) opShare(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	project := strings.TrimSpace(req.Project)
	if project == "" {
		return lanLocalResponse{Error: "project is required"}
	}
	token, err := randomHex16()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	tokenHash := sha256Hex(token)

	var cfg team.LanProjectConfig
	if req.RotateToken {
		cfg, err = m.store.RotateLanToken(project, tokenHash)
	} else {
		locator, locErr := randomHex16()
		if locErr != nil {
			return lanLocalResponse{Error: locErr.Error()}
		}
		cfg, err = m.store.EnableLanSharing(project, locator, tokenHash)
	}
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}

	id, err := m.ensureIdentity()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if err := m.ensureListener(); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	dirURL := m.localDirectoryURL()
	var warning string
	if dirURL != "" {
		if err := m.publishSharedProjects(ctx, dirURL, []team.LanProjectConfig{cfg}); err != nil {
			warning = "已开启共享并生成项目邀请码，但暂无法发布地址到中心注册服务器（局域网直连仍可用，后台将自动重试）。"
		}
	}
	m.wakeSync()

	port := m.listenPort()
	addrs := make([]string, 0)
	if lanLoopbackMode() {
		if port > 0 {
			addrs = append(addrs, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		}
	} else if ips, ipErr := lan.LocalPrivateIPv4s(); ipErr == nil && port > 0 {
		for _, ip := range ips {
			addrs = append(addrs, net.JoinHostPort(ip, strconv.Itoa(port)))
		}
	}
	joinCode, err := lan.EncodeJoinCode(lan.JoinCode{
		Version:      lan.JoinCodeVersion,
		ProjectID:    cfg.Project,
		ProjectName:  cfg.Name,
		Locator:      cfg.Locator,
		CenterPin:    id.MachineID,
		CenterAddrs:  addrs,
		JoinToken:    token,
		LanEpoch:     cfg.Epoch,
		DirectoryURL: dirURL,
	})
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	cfg.HasJoinToken = cfg.TokenHash != ""
	cfg.TokenHash = ""
	return lanLocalResponse{
		OK:                 true,
		Warning:            warning,
		MachineID:          id.MachineID,
		ListenAddr:         m.listenAddr(),
		JoinCode:           joinCode,
		DirectoryURL:       dirURL,
		ProjectConfig:      &cfg,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) opRevokeInvite(req lanLocalRequest) lanLocalResponse {
	project := strings.TrimSpace(req.Project)
	if project == "" {
		return lanLocalResponse{Error: "project is required"}
	}
	cfg, err := m.store.ClearLanToken(project)
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	cfg.HasJoinToken = false
	cfg.TokenHash = ""
	return lanLocalResponse{
		OK:                 true,
		ProjectConfig:      &cfg,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) opUnshare(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	locator := ""
	if cfg, err := m.store.GetLanProject(req.Project); err == nil {
		locator = cfg.Locator
	}
	if err := m.store.DisableLanSharing(req.Project, req.Force); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	m.withdrawSharedProject(ctx, locator)
	m.stopListenerIfIdle()
	m.wakeSync()
	return lanLocalResponse{OK: true, LanProtocolVersion: lanProtocolVersion}
}

func (m *lanManager) opAllowlist(req lanLocalRequest) lanLocalResponse {
	if err := m.store.SetProjectAllowlist(req.Project, req.Machines); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	return lanLocalResponse{OK: true, LanProtocolVersion: lanProtocolVersion}
}

func (m *lanManager) opAttach(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	jc, err := lan.DecodeJoinCode(req.Code)
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	attachReq := lanAttachRequest{
		Project:     jc.ProjectID,
		JoinToken:   jc.JoinToken,
		MachineName: m.defaultMachineName(),
	}
	var reply lanAttachReply
	dirURL := strings.TrimSpace(jc.DirectoryURL)
	if dirURL == "" {
		dirURL = m.localDirectoryURL()
	}
	rp := team.RemoteProject{
		Project:      jc.ProjectID,
		Name:         jc.ProjectName,
		Locator:      jc.Locator,
		CenterPin:    jc.CenterPin,
		CenterAddrs:  jc.CenterAddrs,
		DirectoryURL: dirURL,
		LanEpoch:     jc.LanEpoch,
	}
	var lastErr error
	addrs := m.candidateAddrs(rp)
	tryAttach := func(list []string) (string, bool) {
		for _, addr := range list {
			err := m.doLANJSON(ctx, id, jc.CenterPin, addr, "/v1/lan/attach", attachReq, lanRPCTimeout, &reply)
			if err == nil {
				return addr, true
			}
			lastErr = err
			if !isLanConnectionFailure(err) {
				return "", true
			}
		}
		return "", false
	}
	usedAddr, done := tryAttach(addrs)
	if !done {
		if freshAddr, err := m.refreshRemoteProjectAddrOnce(ctx, id, rp, false); err == nil {
			usedAddr, _ = tryAttach(mergeAddrFront(m.candidateAddrs(rp), freshAddr))
		}
	}
	if usedAddr == "" {
		if lastErr != nil {
			return lanLocalResponse{Error: lastErr.Error()}
		}
		return lanLocalResponse{Error: "no center address available to attach"}
	}
	savedAddrs := mergeAddrFront(jc.CenterAddrs, usedAddr)
	if err := m.store.SaveRemoteProject(team.RemoteProject{
		Project:         jc.ProjectID,
		Name:            reply.ProjectConfig.Name,
		Locator:         jc.Locator,
		CenterPin:       jc.CenterPin,
		CenterAddrs:     savedAddrs,
		DirectoryURL:    dirURL,
		LanEpoch:        reply.ProjectConfig.Epoch,
		JoinToken:       jc.JoinToken,
		State:           "ATTACHED",
		LastConnectedAt: m.now().Unix(),
	}); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	m.wakeSync()
	remote, _ := m.store.ListRemoteProjects()
	for i := range remote {
		remote[i].JoinToken = ""
	}
	return lanLocalResponse{
		OK:                 true,
		MachineID:          id.MachineID,
		RemoteProjects:     remote,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) opDetach(req lanLocalRequest) lanLocalResponse {
	if err := m.store.DeleteRemoteProject(req.Project); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if bindings, err := listLanSessionBindingsForProject(m.home, req.Project); err == nil {
		for _, b := range bindings {
			_ = deleteLanSessionBinding(m.home, b.Platform, b.Native)
		}
	}
	m.wakeSync()
	return lanLocalResponse{OK: true, LanProtocolVersion: lanProtocolVersion}
}

func (m *lanManager) opBackup(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	project := strings.TrimSpace(req.Project)
	if project == "" {
		return lanLocalResponse{Error: "project is required"}
	}
	if !req.BackupNow || req.BackupOn {
		if err := m.store.SetBackupEnabled(project, req.BackupOn); err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
	}
	var backupPath string
	if req.BackupNow {
		p, err := m.pullBackupOnce(ctx, project)
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		backupPath = p
	}
	backups, _ := m.store.ListEnabledBackups()
	return lanLocalResponse{
		OK:                 true,
		BackupPath:         backupPath,
		Backups:            backups,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) opMigrate(ctx context.Context, req lanLocalRequest) lanLocalResponse {
	rp, err := m.store.GetRemoteProject(req.Project)
	if err != nil {
		rp, err = m.store.FindRemoteProjectByNameOrID(req.Project)
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
	}
	id, err := m.ensureIdentity()
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	var snap team.ProjectSnapshot
	pullReq := lanMigratePullRequest{
		Project:           rp.Project,
		TargetMachineName: m.defaultMachineName(),
	}
	if err := m.callRemoteWithRetryLimit(ctx, id, rp, "/v1/lan/migrate-pull", pullReq, lanMigrateTimeout, lanMaxSnapshotBytes, &snap); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if strings.TrimSpace(snap.Project.LanLocator) == "" {
		loc, err := randomHex16()
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		snap.Project.LanLocator = loc
	}
	if strings.TrimSpace(snap.Project.LanTokenHash) == "" {
		tok, err := randomHex16()
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		snap.Project.LanTokenHash = sha256Hex(tok)
	}
	if err := m.store.ImportProjectSnapshotForMachine(snap, true, id.MachineID, m.defaultMachineName()); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	m.clearLocalSessionBindingsForMembers(snap.Members, id.MachineID)
	_ = m.store.DeleteRemoteProject(rp.Project)
	if err := m.ensureListener(); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	m.wakeSync()
	cfg, _ := m.store.GetLanProject(rp.Project)
	cfg.TokenHash = ""
	return lanLocalResponse{
		OK:                 true,
		MachineID:          id.MachineID,
		ListenAddr:         m.listenAddr(),
		ProjectConfig:      &cfg,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) clearLocalSessionBindingsForMembers(members []team.SnapshotMember, localMachineID string) {
	localID := strings.ToLower(strings.TrimSpace(localMachineID))
	if localID == "" || m.home == "" {
		return
	}
	for _, r := range members {
		if strings.ToLower(strings.TrimSpace(r.MachineID)) != localID {
			continue
		}
		if r.Platform != "" && r.Native != "" && !strings.HasPrefix(r.Native, "retired:") {
			_ = deleteLanSessionBinding(m.home, r.Platform, r.Native)
		}
	}
}

func (m *lanManager) opExport(req lanLocalRequest) lanLocalResponse {
	snap, err := m.exportSnapshotWithBackfill(req.Project, req.Retire)
	if err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if req.Retire {
		m.withdrawSharedProject(context.Background(), snap.Project.LanLocator)
		m.stopListenerIfIdle()
		m.wakeSync()
	}
	if fp := strings.TrimSpace(req.FilePath); fp != "" {
		if err := writeJSONAtomic(fp, snap, 0o600); err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		return lanLocalResponse{OK: true, BackupPath: fp, LanProtocolVersion: lanProtocolVersion}
	}
	return lanLocalResponse{OK: true, Snapshot: &snap, LanProtocolVersion: lanProtocolVersion}
}

func (m *lanManager) opImport(req lanLocalRequest) lanLocalResponse {
	var snap team.ProjectSnapshot
	if req.Snapshot != nil {
		snap = *req.Snapshot
	} else if fp := strings.TrimSpace(req.FilePath); fp != "" {
		raw, err := readTeamLanSafeFile(fp, lanMaxSnapshotBytes)
		if err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
	} else {
		return lanLocalResponse{Error: "snapshot or file_path is required"}
	}
	localID := ""
	if id := m.peekIdentity(); id != nil {
		localID = id.MachineID
	}
	if err := m.store.ImportProjectSnapshotForMachine(snap, req.Activate, localID, m.defaultMachineName()); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if req.Activate {
		m.clearLocalSessionBindingsForMembers(snap.Members, localID)
		if err := m.ensureListener(); err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		m.wakeSync()
	}
	cfg, _ := m.store.GetLanProject(snap.ProjectID)
	cfg.TokenHash = ""
	return lanLocalResponse{
		OK:                 true,
		ListenAddr:         m.listenAddr(),
		ProjectConfig:      &cfg,
		LanProtocolVersion: lanProtocolVersion,
	}
}

func (m *lanManager) opRevokeMachine(req lanLocalRequest) lanLocalResponse {
	machineID := strings.ToLower(strings.TrimSpace(req.MachineID))
	if machineID == "" {
		return lanLocalResponse{Error: "machine_id is required"}
	}
	if proj := strings.TrimSpace(req.Project); proj != "" {
		if _, err := m.store.RevokeLanPeerOrTombstone(proj, machineID); err != nil {
			return lanLocalResponse{Error: err.Error()}
		}
		return lanLocalResponse{OK: true, LanProtocolVersion: lanProtocolVersion}
	}
	if err := m.store.RevokeLanMachineOrTombstone(machineID); err != nil {
		return lanLocalResponse{Error: err.Error()}
	}
	if shared, err := m.store.ListLanSharedProjects(); err == nil {
		for _, p := range shared {
			if _, err := m.store.RevokeLanPeerOrTombstone(p.Project, machineID); err != nil {
				return lanLocalResponse{Error: err.Error()}
			}
		}
	}
	return lanLocalResponse{OK: true, LanProtocolVersion: lanProtocolVersion}
}

func randomHex16() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func writeLANJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func decodeLANJSON(r *http.Request, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, lanMaxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > lanMaxBodyBytes {
		return errors.New("request payload exceeds size limit")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("empty request body")
	}
	return json.Unmarshal(raw, dst)
}

func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing to overwrite symlink")
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".lan-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func isLanConnectionFailure(err error) bool {
	if err == nil {
		return false
	}
	var mismatch *lanProtocolMismatchError
	if errors.As(err, &mismatch) {
		return false
	}
	var httpErr *lanHTTPError
	if errors.As(err, &httpErr) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	return false
}
