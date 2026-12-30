package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// process is a server process. The client sees it because their containers share the process
// namespace, and may look into it and kill it because both run as the same user.
type process struct {
	pid     int
	started string // tells it from a later process with the same pid
}

// findServer finds the one process that runs the server. The health check and the commands have
// arguments, so they are not the server.
func findServer() (process, error) {
	paths, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		return process{}, err
	}
	var found []process
	for _, path := range paths {
		command, err := os.ReadFile(path)
		if err != nil || string(command) != "/dfs\x00" {
			continue // also if it has just ended
		}
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(path)))
		if err != nil {
			return process{}, err
		}
		if stat, err := readStat(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			found = append(found, process{pid, stat.started})
		}
	}
	if len(found) != 1 {
		return process{}, fmt.Errorf("there are %d server processes instead of one", len(found))
	}
	return found[0], nil
}

type stat struct{ state, started string }

func readStat(path string) (stat, error) {
	line, err := os.ReadFile(path)
	if err != nil {
		return stat{}, err
	}
	// The name before the last parenthesis can have spaces. The state is field 3, the start 22.
	fields := strings.Fields(string(line[strings.LastIndexByte(string(line), ')')+1:]))
	if len(fields) < 20 {
		return stat{}, fmt.Errorf("%s: %q", path, line)
	}
	return stat{fields[0], fields[19]}, nil
}

func (p process) isRunning() bool {
	stat, err := readStat(fmt.Sprintf("/proc/%d/stat", p.pid))
	return err == nil && stat.started == p.started && stat.state != "Z"
}

// peakMemory is the most memory that the process has had at any moment since its start: the
// kernel keeps this number. The disk cache does not count.
func (p process) peakMemory() (int64, error) {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.pid))
	if err != nil {
		return 0, err
	}
	if !p.isRunning() {
		return 0, errors.New("the server process has ended by itself, so its memory is not known")
	}
	for line := range strings.Lines(string(status)) {
		if value, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			kilobytes, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(value), " kB"), 10, 64)
			if err != nil || kilobytes <= 0 {
				return 0, fmt.Errorf("cannot read the memory of the server from %q", line)
			}
			return kilobytes * 1024, nil
		}
	}
	return 0, errors.New("the kernel does not say how much memory the server has used")
}

// openContent looks at the content that the server has open: the size of the file, which grows
// during an Upload, and the position in it, which moves during a Download. The kernel moves the
// position only at the end of a call of sendfile, which can send hundreds of megabytes. Until then,
// the server is further than it says. It is exact only while the process is stopped, because that
// ends the call.
func (p process) openContent() (size, position int64, err error) {
	links, err := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", p.pid))
	if err != nil {
		return 0, 0, err
	}
	for _, link := range links {
		if path, err := os.Readlink(link); err != nil || !strings.HasPrefix(path, "/data/content/") {
			continue
		}
		file, err := os.Stat(link)
		if err != nil {
			return 0, 0, err
		}
		info, err := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/%s", p.pid, filepath.Base(link)))
		if err != nil {
			return 0, 0, err
		}
		if _, err := fmt.Sscanf(string(info), "pos: %d", &position); err != nil {
			return 0, 0, fmt.Errorf("position in %q: %w", info, err)
		}
		return file.Size(), position, nil
	}
	return 0, 0, errors.New("the server has no content open")
}

// stop halts the process with all its threads. From then on, nothing in it changes.
func (p process) stop() error {
	if !p.isRunning() {
		return errors.New("the server process has ended by itself")
	}
	if err := syscall.Kill(p.pid, syscall.SIGSTOP); err != nil {
		return fmt.Errorf("stop the server: %w", err)
	}
	return eventually("the server does not stop", func() error {
		threads, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/stat", p.pid))
		if err != nil || len(threads) == 0 {
			return errors.Join(err, errors.New("it has no threads"))
		}
		for _, path := range threads {
			if stat, err := readStat(path); err != nil || stat.state != "T" {
				return errors.Join(err, fmt.Errorf("a thread is in state %q", stat.state))
			}
		}
		return nil
	})
}

func (p process) kill() error {
	if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill the server: %w", err)
	}
	return eventually("the server is still there after the kill", func() error {
		if p.isRunning() {
			return errors.New("it is running")
		}
		return nil
	})
}

// eventually tries again until there is no error, for up to a minute.
func eventually(what string, try func() error) error {
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		err := try()
		if err == nil {
			return nil
		} else if time.Now().After(deadline) {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
}
