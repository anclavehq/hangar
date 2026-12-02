package harness

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	readyTimeout = 60 * time.Second
	stopTimeout  = 60 * time.Second
	logTailBytes = 4096
)

type ServerConfig struct {
	DataDir      string
	APIPort      int
	S3Port       int
	AdminToken   string
	MasterKeyB64 string
	Compression  bool
	SyncWrites   bool
}

func (c ServerConfig) APIURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", c.APIPort)
}

func (c ServerConfig) S3URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", c.S3Port)
}

type ConfigFormat int

const (
	ConfigCurrent ConfigFormat = iota
	ConfigV015
)

func (f ConfigFormat) gcSection() string {
	if f == ConfigV015 {
		return "[garbage_collection]\ninterval_hours = 1000"
	}
	return "[gc]\ninterval = \"1000h\""
}

func (f ConfigFormat) masterKeyName() string {
	if f == ConfigV015 {
		return "master_key_b64"
	}
	return "master_key"
}

func (c ServerConfig) Write(path string, format ConfigFormat) error {
	content := fmt.Sprintf(`data_directory = %q

[api]
bind_addr = "127.0.0.1:%d"
admin_token = %q

[storage]
chunk_size = 4194304
enable_compression = %t
sync_writes = %t

%s

[security]
%s = %q

[s3]
enabled = true
bind_addr = "127.0.0.1:%d"
region = "us-east-1"
`, c.DataDir, c.APIPort, c.AdminToken, c.Compression, c.SyncWrites, format.gcSection(), format.masterKeyName(), c.MasterKeyB64, c.S3Port)

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

type Server struct {
	Binary     string
	ConfigPath string
	LogPath    string
	Config     ServerConfig

	cmd    *exec.Cmd
	exited chan error
	log    *os.File
}

func StartServer(binary, configPath, logPath string, cfg ServerConfig, format ConfigFormat, label string) (*Server, error) {
	if err := cfg.Write(configPath, format); err != nil {
		return nil, err
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open server log %s: %w", logPath, err)
	}
	fmt.Fprintf(logFile, "\n===== %s %s (%s) =====\n", time.Now().Format(time.RFC3339), label, binary)

	cmd := exec.Command(binary, "server", "-c", configPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start %s: %w", binary, err)
	}

	s := &Server{
		Binary:     binary,
		ConfigPath: configPath,
		LogPath:    logPath,
		Config:     cfg,
		cmd:        cmd,
		exited:     make(chan error, 1),
		log:        logFile,
	}
	go func() { s.exited <- cmd.Wait() }()

	if err := s.waitReady(); err != nil {
		_ = s.Kill()
		return nil, fmt.Errorf("%s not ready: %w\n--- log tail ---\n%s", label, err, tailFile(logPath))
	}
	return s, nil
}

func (s *Server) waitReady() error {
	deadline := time.Now().Add(readyTimeout)
	client := &http.Client{Timeout: time.Second}

	for time.Now().Before(deadline) {
		select {
		case err := <-s.exited:
			s.exited <- err
			return fmt.Errorf("process exited: %v", err)
		default:
		}

		if apiReady(client, s.Config.APIURL()) && portOpen(s.Config.S3Port) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("timed out waiting for /healthz and the S3 port")
}

func apiReady(client *http.Client, base string) bool {
	resp, err := client.Get(base + "/healthz")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func portOpen(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (s *Server) Stop() error {
	defer s.closeLog()

	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("signal %s: %w", s.Binary, err)
	}

	select {
	case err := <-s.exited:
		if err != nil {
			return fmt.Errorf("server exited uncleanly: %w", err)
		}
		return nil
	case <-time.After(stopTimeout):
		_ = s.cmd.Process.Kill()
		<-s.exited
		return fmt.Errorf("server did not stop within %s", stopTimeout)
	}
}

func (s *Server) Kill() error {
	defer s.closeLog()

	if err := s.cmd.Process.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill %s: %w", s.Binary, err)
	}
	<-s.exited
	return nil
}

func (s *Server) closeLog() {
	if s.log != nil {
		_ = s.log.Close()
		s.log = nil
	}
}

func tailFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	if len(data) > logTailBytes {
		data = data[len(data)-logTailBytes:]
	}
	return string(data)
}

func CountLogOccurrences(path, needle string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read log %s: %w", path, err)
	}
	return bytes.Count(data, []byte(needle)), nil
}

func LogSection(path, label string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read log %s: %w", path, err)
	}

	marker := " " + label + " ("
	text := string(data)
	start := strings.LastIndex(text, marker)
	if start < 0 {
		return "", fmt.Errorf("no log section for %s", label)
	}

	section := text[start:]
	if next := strings.Index(section[len(marker):], "\n===== "); next >= 0 {
		section = section[:len(marker)+next]
	}
	return section, nil
}
