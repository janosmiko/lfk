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

// The count can be stale by the time kubectl lists pods (a rollout adds one),
// so kubectl gets the ceiling, not the exact count.
func TestWorkloadLogArgs_FollowUsesCeilingAsLimit(t *testing.T) {
	fakeWorkloadKubectl(t, 35)
	args, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.NoError(t, err)
	assert.Contains(t, args, fmt.Sprintf("--max-log-requests=%d", ui.ConfigLogMaxStreams))
}

// Falling back to kind/name would quietly follow one pod of many.
func TestWorkloadLogArgs_SelectorLookupFailureIsAnError(t *testing.T) {
	fakeKubectl(t, `echo "forbidden" >&2; exit 1`)
	_, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "deployment/web")
}

func TestWorkloadLogArgs_OverCeilingIsAClearError(t *testing.T) {
	fakeWorkloadKubectl(t, ui.ConfigLogMaxStreams+1)
	_, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprint(ui.ConfigLogMaxStreams))
}

// A failed count must not block the stream: kubectl still enforces the ceiling.
func TestWorkloadLogArgs_CountFailureStillStreams(t *testing.T) {
	fakeWorkloadKubectl(t, -1)
	args, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.NoError(t, err)
	assert.Contains(t, args, fmt.Sprintf("--max-log-requests=%d", ui.ConfigLogMaxStreams))
}

// A ceiling below the old default of 20 must still bind kubectl when the count
// cannot run.
func TestWorkloadLogArgs_SmallCeilingBindsKubectl(t *testing.T) {
	orig := ui.ConfigLogMaxStreams
	t.Cleanup(func() { ui.ConfigLogMaxStreams = orig })
	ui.ConfigLogMaxStreams = 5
	fakeWorkloadKubectl(t, -1)
	args, err := workloadLogArgs(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx", true)
	require.NoError(t, err)
	assert.Contains(t, args, "--max-log-requests=5")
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

// A pod must match both selector parts, or neighbors sharing app=web leak in.
func TestKubectlGetPodSelector_KeepsMatchExpressions(t *testing.T) {
	fakeKubectl(t, `echo '{"spec":{"selector":{"matchLabels":{"app":"web"},"matchExpressions":[{"key":"tier","operator":"In","values":["frontend"]}]}}}'`)
	got := kubectlGetPodSelector(t.Context(), "kubectl", "", "ns", "Deployment", "web", "kctx")
	assert.Equal(t, "app=web,tier in (frontend)", got)
}

func TestKubectlGetPodSelector_ServiceFlatMap(t *testing.T) {
	fakeKubectl(t, `echo '{"spec":{"selector":{"tier":"front","app":"web"}}}'`)
	got := kubectlGetPodSelector(t.Context(), "kubectl", "", "ns", "Service", "web", "kctx")
	assert.Equal(t, "app=web,tier=front", got)
}

// The stream sentinel also carries Deployment/StatefulSet/... errors, so the
// status must not call them CronJob failures.
func TestWorkloadStreamErrorIsNotLabelledCronJob(t *testing.T) {
	m := Model{mode: modeLogs, width: 80, height: 40}
	m.applyCronJobSentinelLine(cronJobErrorSentinel + "deployment/web has 101 log streams")
	assert.NotContains(t, m.statusMessage, "CronJob")
	assert.Contains(t, m.statusMessage, "deployment/web")
}
