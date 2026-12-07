package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/logger"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

// startMultiLogStream spawns one kubectl logs process per selected item and
// merges their output into a single log channel. This supports streaming logs
// from multiple pods or parent resources simultaneously.
func (m *Model) startMultiLogStream(items []model.Item) (tea.Model, tea.Cmd) {
	kubectlPath, err := k8s.KubectlPath()
	if err != nil {
		return m, func() tea.Msg { return actionResultMsg{err: fmt.Errorf("kubectl not found: %w", err)} }
	}

	previousMode := m.mode
	m.openMultiLogViewer(fmt.Sprintf("Logs: %d resources", len(items)), items)

	ctx, cancel := context.WithCancel(context.Background())
	m.logView.cancel = cancel
	ch := make(chan string, 256)
	m.logView.ch = ch

	kctx := m.nav.Context
	ns := m.resolveNamespace()

	var wg sync.WaitGroup
	started := 0
	var lastErr error
	for _, item := range items {
		if err := m.startMultiLogItem(ctx, &wg, ch, kubectlPath, kctx, ns, item, true); err != nil {
			lastErr = err
			continue
		}
		started++
	}

	// Close the channel once all goroutines finish.
	go func() {
		wg.Wait()
		close(ch)
	}()

	if started == 0 {
		cancel()
		m.mode = previousMode
		msg := fmt.Sprintf("Failed to start logs for %d resources", len(items))
		if lastErr != nil {
			msg = fmt.Sprintf("%s: %v", msg, lastErr)
		}
		m.setStatusMessage(msg, true)
		return m, scheduleStatusClear()
	}

	return m, m.waitForLogLine()
}

// openMultiLogViewer switches to the log viewer for a stream merged from
// several sources, which has no history to page back through.
func (m *Model) openMultiLogViewer(title string, items []model.Item) {
	m.mode = modeLogs
	m.resetLogBuffer()
	m.logView.scroll = 0
	m.logView.follow = true
	m.logView.wrap = m.viewerPrefs[prefLogWrap]
	m.logView.lineNumbers = true
	m.logView.timestamps = m.viewerPrefs[prefLogShowTimestamps]
	m.logView.hidePrefixes = !m.viewerPrefs[prefLogShowPrefixes]
	m.logView.previewVisible = m.viewerPrefs[prefLogShowPreview]
	m.logView.previous = false
	m.logView.isMulti = true
	m.logView.multiItems = items
	m.logView.childLogs = false
	m.logView.title = title
	m.logView.tailLines = ui.ConfigLogTailLines
	m.logView.hasMoreHistory = false // too complex to deduplicate across multiple streams
	m.logView.loadingHistory = false
	m.logView.cursor = 0 // will track end as lines stream in with follow mode
	m.logView.visualMode = false
	m.logView.visualStart = 0
}

// verbose is true for the initial start (DBG entry, info-level command
// trace) and false for a restart, which logs its own quieter messages.
func (m *Model) startMultiLogItem(
	ctx context.Context, wg *sync.WaitGroup, ch chan<- string,
	kubectlPath, kctx, ns string, item model.Item, verbose bool,
) error {
	itemCtx := kctx
	if item.ClusterName != "" {
		itemCtx = item.ClusterName
	}
	itemNs := ns
	if item.Namespace != "" {
		itemNs = item.Namespace
	}

	kind := item.Kind
	if kind == "" {
		kind = m.nav.ResourceType.Kind
	}

	followFlag := "-f"
	if m.logView.previous {
		followFlag = "--previous"
	}
	var args []string
	switch kind {
	case "Pod":
		args = []string{
			"logs", item.Name, "--all-containers=true", "--prefix", followFlag,
			"--max-log-requests=20", "-n", itemNs, "--context", m.kubectlContext(itemCtx),
		}
	default:
		resourceRef := strings.ToLower(kind) + "/" + item.Name
		args = []string{
			"logs", resourceRef, "--all-containers=true", "--prefix", followFlag,
			"--max-log-requests=20", "-n", itemNs, "--context", m.kubectlContext(itemCtx),
		}
	}

	// Add --tail for initial loading.
	if m.logView.tailLines > 0 {
		args = append(args, fmt.Sprintf("--tail=%d", m.logView.tailLines))
	}

	args = append(args, "--timestamps")

	if verbose {
		m.addLogEntry("DBG", "kubectl "+logger.Redact(strings.Join(args, " ")))
	}

	kubeconfig := m.client.KubeconfigPathForContext(itemCtx)
	if verbose {
		logger.Info("Starting multi-log kubectl",
			"item", item.Name,
			"context", logger.Redact(itemCtx),
			"args", logger.Redact(strings.Join(args, " ")),
			"kubeconfig", logger.Redact(kubeconfig))
	}

	cmd, stdout, err := startKubectl(ctx, kubectlPath, kubeconfig, args)
	if err != nil {
		logger.Error("Failed to start kubectl logs (multi-pod)", "error", err, "pod", item.Name, "namespace", logger.Redact(itemNs), "context", logger.Redact(itemCtx))
		return err
	}

	wg.Go(func() {
		defer cmd.Wait() //nolint:errcheck
		pumpLines(ctx, stdout, ch)
	})

	return nil
}

// startKubectl starts kubectl with stderr folded into the returned stdout, so
// kubectl errors reach the viewer as lines.
func startKubectl(ctx context.Context, kubectlPath, kubeconfig string, args []string) (*exec.Cmd, io.Reader, error) {
	cmd := exec.CommandContext(ctx, kubectlPath, k8s.DemoKubectlArgs(args)...)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfig)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return cmd, stdout, nil
}

const maxLogLineBytes = 1 << 20

// pumpLines cuts an over-long line short, as stopping on it leaves kubectl
// blocked on a full pipe. lastPod is the last "[pod/" line from --prefix,
// which kubectl's own errors never carry.
func pumpLines(ctx context.Context, r io.Reader, ch chan<- string) (lastPod string) {
	br := bufio.NewReaderSize(r, 256*1024)
	var line []byte
	cut := false
	for {
		frag, more, err := br.ReadLine()
		if err != nil && len(line) == 0 {
			return lastPod
		}
		if err == nil {
			keep := min(len(frag), maxLogLineBytes-len(line))
			cut = cut || keep < len(frag)
			line = append(line, frag[:keep]...)
			if more {
				continue
			}
		}
		if cut {
			// Drop a rune the cut split, so the line stays valid UTF-8.
			i := len(line) - 1
			for i > 0 && !utf8.RuneStart(line[i]) {
				i--
			}
			if !utf8.FullRune(line[i:]) {
				line = line[:i]
			}
			cut = false
		}
		text := string(line)
		select {
		case ch <- text:
		case <-ctx.Done():
			return lastPod
		}
		if strings.HasPrefix(text, "[pod/") {
			lastPod = text
		}
		if err != nil {
			return lastPod
		}
		line = line[:0]
	}
}

// restartMultiLogStream restarts a multi-log stream using stored items,
// preserving current viewer settings (used when toggling timestamps).
func (m Model) restartMultiLogStream() (Model, tea.Cmd) {
	kubectlPath, err := k8s.KubectlPath()
	if err != nil {
		return m, func() tea.Msg { return actionResultMsg{err: fmt.Errorf("kubectl not found: %w", err)} }
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.logView.cancel = cancel
	ch := make(chan string, 256)
	m.logView.ch = ch

	kctx := m.nav.Context
	ns := m.resolveNamespace()
	items := m.logView.multiItems

	var wg sync.WaitGroup
	for _, item := range items {
		_ = m.startMultiLogItem(ctx, &wg, ch, kubectlPath, kctx, ns, item, false)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	return m, m.waitForLogLine()
}
