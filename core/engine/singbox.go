package engine

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

const singBoxStopTimeout = 2 * time.Second

// singBoxLogTailBytes 是异常退出时随错误带出的日志尾部长度。sing-box 的致命错误
// （如 "initial rule-set: ..."）就在最后几行，够定位又不至于把整段日志塞进 UI。
const singBoxLogTailBytes = 2048

// Small process contract shared by os/exec and Windows atomic Job creation.
type singBoxCommand struct {
	Process *os.Process
	wait    func() error
}

func (c *singBoxCommand) Wait() error { return c.wait() }
func wrapSingBoxCommand(cmd *exec.Cmd) *singBoxCommand {
	return &singBoxCommand{Process: cmd.Process, wait: cmd.Wait}
}

type SingBoxProcess struct {
	mu                 sync.Mutex
	cmd                *singBoxCommand
	pipeW              io.Closer
	exited             chan struct{}
	stopping           bool
	configPath         string
	statePath          string
	ruleSetSnapshotDir string
	onExit             func(error)
}

func (s *SingBoxProcess) leaseFor(cmd *singBoxCommand) io.Closer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == cmd {
		return s.pipeW
	}
	return nil
}

// onExit 在 sing-box 子进程非正常退出（不是我们主动 Stop）时被调用。
// 必需而非可选：sing-box 的启动期错误（规则集首次下载失败、路由构造失败等）
// 都发生在 spawn 之后，check 阶段查不出来；没人盯着退出码，调用方会一直停在
// "已连接"，用户看到的是"已连接但整机没网"。
func NewSingBoxProcess(basePath, statePath string, onExit func(error)) *SingBoxProcess {
	return &SingBoxProcess{
		configPath: filepath.Join(basePath, "sing-box.json"),
		statePath:  statePath,
		onExit:     onExit,
	}
}

func (s *SingBoxProcess) Start(profile *config.Profile, socksAddr, vpnServerIP string, enterpriseDNS []string, underlayInterface string, refreshRoutes []config.RuleSetRefreshRoute, refreshOnly bool) error {
	var port int
	if socksAddr != "" {
		_, portStr, ok := strings.Cut(socksAddr, ":")
		if !ok {
			return fmt.Errorf("invalid socks addr: %s", socksAddr)
		}
		port, _ = strconv.Atoi(portStr)
		if port == 0 {
			return fmt.Errorf("invalid socks addr: %s", socksAddr)
		}
	}
	// The acquisition session deliberately uses a direct-only cloned scenario.
	// Do not apply the user's formal AnyConnect ingress requirement before that
	// clone is generated, otherwise a proxy-fetched rule cannot cold-start while
	// the user's traffic scenario happens to use AnyConnect.
	if !refreshOnly && profile.ActiveVPNLine() != nil && port == 0 {
		return fmt.Errorf("active AnyConnect line requires a SOCKS address")
	}

	var cfgData []byte
	var err error
	if refreshOnly {
		cfgData, err = config.GenerateSingBoxRuleSetRefresh(profile, s.statePath, refreshRoutes)
	} else {
		cfgData, err = config.GenerateSingBoxDesktopWithRefresh(profile, port, vpnServerIP, s.statePath, enterpriseDNS, underlayInterface, refreshRoutes)
	}
	if err != nil {
		return fmt.Errorf("generate config: %w", err)
	}
	return s.startConfig(cfgData)
}

func (s *SingBoxProcess) startConfig(cfgData []byte) error {
	// 0600：配置内含订阅节点的明文密码，且由同一 root 进程写入并启动 sing-box，
	// 无需他人可读
	if err := os.WriteFile(s.configPath, cfgData, 0600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}

	slog.Info("sing-box config written", "path", s.configPath)

	singboxBin, err := findSingBox()
	if err != nil {
		return err
	}
	check := exec.Command(singboxBin, "check", "-c", s.configPath, "-D", filepath.Dir(s.configPath))
	if output, err := check.CombinedOutput(); err != nil {
		return fmt.Errorf("check config: %w: %s", err, strings.TrimSpace(string(output)))
	}

	logWriter := &singBoxLogWriter{}
	cmd, pipeW, err := startSingBoxCmd(singboxBin, s.configPath, filepath.Dir(s.configPath), logWriter)
	if err != nil {
		return err
	}

	exited := make(chan struct{})
	s.mu.Lock()
	s.cmd = cmd
	s.stopping = false
	s.pipeW = pipeW
	s.exited = exited
	s.mu.Unlock()

	go s.watch(cmd, exited, logWriter)

	slog.Info("sing-box started", "pid", cmd.Process.Pid)
	return nil
}

// watch 独占 cmd.Wait()：先关 exited 让 stop() 能同步等到回收，再判断这次退出
// 是不是我们主动要的，不是就把 sing-box 自己打印的错误尾部交给 onExit。
func (s *SingBoxProcess) watch(cmd *singBoxCommand, exited chan struct{}, logWriter *singBoxLogWriter) {
	waitErr := cmd.Wait()
	// Owned platform leases release their OS handles/thread after natural exit.
	// The stable Darwin pipe sentinel retains its existing cleanup contract.
	if lease, ok := s.leaseFor(cmd).(interface{ ProcessExited() }); ok {
		lease.ProcessExited()
	}
	close(exited)

	s.mu.Lock()
	expected := s.stopping || s.cmd != cmd
	onExit := s.onExit
	s.mu.Unlock()
	if expected || onExit == nil {
		return
	}

	reason := "exit status 0"
	if waitErr != nil {
		reason = waitErr.Error()
	}
	if tail := logWriter.Tail(); tail != "" {
		reason += ": " + tail
	}
	onExit(fmt.Errorf("sing-box 异常退出: %s", reason))
}

func (s *SingBoxProcess) Stop() {
	s.stop(singBoxStopTimeout)
}

func (s *SingBoxProcess) stop(timeout time.Duration) {
	s.mu.Lock()
	s.stopping = true
	cmd := s.cmd
	pipeW := s.pipeW
	exited := s.exited
	snapshotDir := s.ruleSetSnapshotDir
	s.ruleSetSnapshotDir = ""
	s.cmd = nil
	s.pipeW = nil
	s.exited = nil
	s.mu.Unlock()

	if pipeW != nil {
		pipeW.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
		if exited == nil {
			// 没有 watch goroutine（未经 startConfig 构造的实例）时自己回收。
			done := make(chan struct{})
			exited = done
			go func() { _ = cmd.Wait(); close(done) }()
		}
		select {
		case <-exited:
		case <-time.After(timeout):
			slog.Warn("sing-box did not stop in time, killing it", "timeout", timeout)
			_ = cmd.Process.Kill()
			<-exited
		}
	}
	os.Remove(s.configPath)
	if snapshotDir != "" {
		_ = os.RemoveAll(snapshotDir)
	}
}

type singBoxLogWriter struct {
	mu   sync.Mutex
	tail []byte
}

// Tail 返回最近 singBoxLogTailBytes 字节的输出，供异常退出时定位原因。
func (w *singBoxLogWriter) Tail() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(string(w.tail))
}

func (w *singBoxLogWriter) Write(p []byte) (int, error) {
	_, _ = os.Stdout.Write(p)

	w.mu.Lock()
	w.tail = append(w.tail, p...)
	if len(w.tail) > singBoxLogTailBytes {
		w.tail = append(w.tail[:0], w.tail[len(w.tail)-singBoxLogTailBytes:]...)
	}
	w.mu.Unlock()
	return len(p), nil
}
