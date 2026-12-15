package app

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/janosmiko/lfk/internal/ui"
)

// fakeWorkloadKubectl answers the selector lookup for deployment/web and
// prints `streams` container names for the pod query (exit 1 when negative).
func fakeWorkloadKubectl(t *testing.T, streams int) (argvLog string) {
	t.Helper()
	argvLog = t.TempDir() + "/calls"
	fakeKubectl(t, fmt.Sprintf(`
echo "$*" >> %s
if [ "$1" = "get" ] && [ "$2" = "deployment/web" ]; then
  echo '{"spec":{"selector":{"matchLabels":{"app":"web"}}}}'
elif [ "$1" = "get" ] && [ "$2" = "pods" ]; then
  [ %d -lt 0 ] && exit 1
  i=0; while [ $i -lt %d ]; do printf 'c%%d ' $i; i=$((i+1)); done; echo
fi
`, argvLog, streams, streams))
	return argvLog
}

func TestWorkloadLogArgs_FollowRaisesLimitToStreamCount(t *testing.T) {
	fakeWorkloadKubectl(t, 35)
	args, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.NoError(t, err)
	assert.Contains(t, args, "--max-log-requests=35")
}

func TestWorkloadLogArgs_SmallWorkloadKeepsDefaultLimit(t *testing.T) {
	fakeWorkloadKubectl(t, 3)
	args, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.NoError(t, err)
	assert.Contains(t, args, "--max-log-requests=20")
}

func TestWorkloadLogArgs_OverCeilingIsAClearError(t *testing.T) {
	fakeWorkloadKubectl(t, ui.ConfigLogMaxStreams+1)
	_, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprint(ui.ConfigLogMaxStreams))
}

// A failed count must not block the stream: kubectl still gets its say.
func TestWorkloadLogArgs_CountFailureKeepsDefaultLimit(t *testing.T) {
	fakeWorkloadKubectl(t, -1)
	args, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.NoError(t, err)
	assert.Contains(t, args, "--max-log-requests=20")
}

// kubectl only enforces the limit when following, so a snapshot skips the count.
func TestWorkloadLogArgs_NoFollowSkipsCount(t *testing.T) {
	calls := fakeWorkloadKubectl(t, 500)
	args, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", false)
	require.NoError(t, err)
	assert.Contains(t, args, "--max-log-requests=20")
	log, err := os.ReadFile(calls)
	require.NoError(t, err)
	assert.NotContains(t, string(log), "get pods")
}

func TestWorkloadLogArgs_CeilingComesFromConfig(t *testing.T) {
	orig := ui.ConfigLogMaxStreams
	t.Cleanup(func() { ui.ConfigLogMaxStreams = orig })
	ui.ConfigLogMaxStreams = 10
	fakeWorkloadKubectl(t, 15)
	_, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit of 10")
}
