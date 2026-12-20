#!/bin/sh
# Runs inside the test container as the unprivileged user "tester". /work holds the
# cross-built test binaries and the lazarus binary (read-only). Exits non-zero if any step fails.
set -u
W=/work
fails=0
LOG=/tmp/step.log
# run <filter-regex> <cmd...>: runs cmd, prints the lines matching the filter, records failure.
run() {
  filter=$1; shift
  "$@" >"$LOG" 2>&1
  rc=$?
  grep -E "$filter" "$LOG" || true
  if [ "$rc" -ne 0 ]; then
    echo "--- STEP FAILED (exit $rc); last lines:"; tail -40 "$LOG"
    fails=$((fails + 1))
  fi
}
step() { echo; echo "=== $*"; }
TESTLINES='^(--- |ok|PASS|FAIL)|_test.go:[0-9]+:'

echo "distro: $(. /etc/os-release; echo "$PRETTY_NAME"); kernel $(uname -r); $(tmux -V); bash $(bash -c 'echo $BASH_VERSION'); $(zsh --version)"

step "platform/linux unit tests, no D-Bus (D-Bus tests must skip)"
run "$TESTLINES" env -u DBUS_SESSION_BUS_ADDRESS "$W/linux.test" -test.count=1 -test.v

step "platform/linux D-Bus tests on a private session bus (fake UPower/logind/Notifications, real gnome-keyring)"
run "$TESTLINES" dbus-run-session -- sh -c '
  printf "lazarus-test" | gnome-keyring-daemon --unlock --components=secrets >/dev/null 2>&1
  exec '"$W"'/linux.test -test.count=1 -test.v -test.run "Power|Secret|Notifier"'

step "kitty adapter tests"
run "$TESTLINES" "$W/kitty.test" -test.count=1 -test.v
step "wezterm adapter tests"
run "$TESTLINES" "$W/wezterm.test" -test.count=1 -test.v

step "core, store, hook, shell and adapter unit tests"
for t in "$W"/core_*.test "$W"/store_*.test "$W"/hook.test "$W"/adapters_*.test; do
  name=$(basename "$t" .test); pkgdir=$(echo "$name" | tr _ /)
  run '^(ok|PASS|FAIL|--- FAIL)' sh -c "mkdir -p /tmp/u/internal/$pkgdir && cp -R /work/testdata-root /tmp/u/testdata 2>/dev/null; cd /tmp/u/internal/$pkgdir && $t -test.count=1"
done

step "§19 crash scenario (real tmux + zsh, fake claude) — L1"
run '_test.go:[0-9]+: test|^(--- |ok|PASS|FAIL)' sh -c 'mkdir -p /tmp/c/internal/app /tmp/c/bin && cp /work/lazarus /tmp/c/bin/lazarus && cd /tmp/c/internal/app && LAZARUS_TEST_TMUX=1 LAZARUS_TEST_NO_SECRETS=1 /work/crash.test -test.run TestCrashScenario -test.count=1 -test.v -test.timeout 300s'

step "tmux-only smoke test"
run '.' sh "$W/smoke.sh"

step "lazarus bench (fork counter through strace)"
run 'fork|prompt|FAIL' timeout 600 env LAZARUS_HOME=/tmp/lazarus-bench "$W/lazarus" bench

echo
if [ "$fails" -eq 0 ]; then echo "ALL STEPS PASSED"; else echo "$fails STEP(S) FAILED"; fi
exit "$fails"
