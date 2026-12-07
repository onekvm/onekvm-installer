package installer

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

const userdataWriteProtocolFile = "usr/share/onekvm/userdata-write-protocol"

var (
	userdataLeaseHelper  = "/usr/bin/onekvm-extension-host"
	userdataLeaseTimeout = 30 * time.Second
)

type activeLease struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	refs  int
}

var (
	leaseMu      sync.Mutex
	activeLeases = map[string]*activeLease{}
)

// AcquireUserdataWriteLease requests a writable userdata mount on systems that
// keep userdata read-only while idle (NanoKVM kvmfs / userdata-write-protocol).
// Nested calls for the same root share one helper process until all callers
// release. On systems without the protocol marker it returns a no-op release.
func AcquireUserdataWriteLease(root string) (func() error, error) {
	if root == "" {
		root = "/"
	}
	if _, err := os.Stat(filepath.Join(root, userdataWriteProtocolFile)); err != nil {
		if os.IsNotExist(err) {
			return func() error { return nil }, nil
		}
		return nil, err
	}

	leaseMu.Lock()
	defer leaseMu.Unlock()

	if lease := activeLeases[root]; lease != nil {
		lease.refs++
		return leaseReleaser(root, lease), nil
	}

	helper := userdataLeaseHelper
	cmd := exec.Command(helper, "storage-write-lease")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acquire userdata write lease: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acquire userdata write lease: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acquire userdata write lease: %w", err)
	}

	type replyResult struct {
		reply [3]byte
		err   error
	}
	ch := make(chan replyResult, 1)
	go func() {
		var r replyResult
		_, r.err = io.ReadFull(stdout, r.reply[:])
		ch <- r
	}()

	ctx, cancel := context.WithTimeout(context.Background(), userdataLeaseTimeout)
	defer cancel()
	select {
	case r := <-ch:
		if r.err != nil || string(r.reply[:]) != "ok\n" {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if r.err != nil {
				return nil, fmt.Errorf("acquire userdata write lease: %w", r.err)
			}
			return nil, fmt.Errorf("acquire userdata write lease: unexpected reply %q", string(r.reply[:]))
		}
	case <-ctx.Done():
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("acquire userdata write lease: timed out waiting for %s", helper)
	}

	lease := &activeLease{cmd: cmd, stdin: stdin, refs: 1}
	activeLeases[root] = lease
	return leaseReleaser(root, lease), nil
}

func leaseReleaser(root string, lease *activeLease) func() error {
	var once sync.Once
	var releaseErr error
	return func() error {
		once.Do(func() {
			leaseMu.Lock()
			lease.refs--
			if lease.refs > 0 {
				leaseMu.Unlock()
				return
			}
			if activeLeases[root] == lease {
				delete(activeLeases, root)
			}
			leaseMu.Unlock()

			closeErr := lease.stdin.Close()
			waitErr := lease.cmd.Wait()
			if closeErr != nil {
				releaseErr = closeErr
			} else if waitErr != nil {
				releaseErr = fmt.Errorf("release userdata write lease: %w", waitErr)
			}
		})
		return releaseErr
	}
}
