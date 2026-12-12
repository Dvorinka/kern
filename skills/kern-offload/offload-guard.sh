#!/usr/bin/env bash
# kern offload guard — Claude Code PreToolUse hook for the Bash tool.
#
# Blocks heavy local builds (Gradle, Maven, Bazel, release cargo, docker
# build, flutter build) when this machine is short on memory or CPU, and tells
# the agent the `kern exec` command to run instead. Exit 2 = block; stderr is
# fed back to the model. Anything it cannot parse is allowed (fail open).
#
# Env:
#   KERN_OFFLOAD=always|auto|off   default auto (block only under pressure)
#   KERN_OFFLOAD_MIN_MEM_GB        default 8; MemAvailable below this = pressure
# Per command: prefix with KERN_LOCAL=1 to run locally anyway.
set -u

mode=${KERN_OFFLOAD:-auto}
[ "$mode" = off ] && exit 0

input=$(cat)
cmd=$(printf '%s' "$input" | jq -r '.tool_input.command // empty' 2>/dev/null) || exit 0
[ -n "$cmd" ] || exit 0

# Already offloaded, or explicitly opted out.
case "$cmd" in
*"kern exec"* | *KERN_LOCAL=1*) exit 0 ;;
esac

# Command position: start of line or after ; & | ( `, allowing VAR=x and
# time/nice/nohup/env prefixes. Keeps `grep gradle src` from matching.
b='(^|[;&|(`])[[:space:]]*([A-Za-z_][A-Za-z0-9_]*=[^[:space:]]*[[:space:]]+|(time|nice|nohup|env)[[:space:]]+)*'
# Path prefixes exclude quotes: `f("./gradlew build")` in source code or a
# heredoc mentions a build tool; it does not run one.
heavy="${b}([^[:space:]\"'\`]*/)?(gradlew|gradle|mvnw|mvn|bazel|bazelisk)[[:space:]]+[^;&|]*[a-zA-Z]"
heavy="$heavy|${b}cargo[[:space:]]+(build|test|bench|install)[^;&|]*--release"
heavy="$heavy|${b}docker[[:space:]]+(buildx[[:space:]]+)?build[[:space:]]"
heavy="$heavy|${b}docker[[:space:]]+compose[[:space:]]+([^;&|]*[[:space:]])?build"
heavy="$heavy|${b}flutter[[:space:]]+build[[:space:]]"
heavy="$heavy|${b}(npx[[:space:]]+)?(react-native|expo)[[:space:]]+run-android"
printf '%s' "$cmd" | grep -Eq "$heavy" || exit 0

# Cheap Gradle/Maven housekeeping stays local.
if printf '%s' "$cmd" | grep -Eq '(gradlew|gradle|mvnw|mvn)[[:space:]]+(-v|--version|--stop|help|tasks|wrapper)([[:space:]]|$)'; then
  exit 0
fi

reason=""
if [ "$mode" = always ]; then
  reason="KERN_OFFLOAD=always"
else
  min_gb=${KERN_OFFLOAD_MIN_MEM_GB:-8}
  avail_kb=$(awk '/^MemAvailable:/{print $2}' /proc/meminfo 2>/dev/null)
  if [ -n "${avail_kb:-}" ] && [ "$avail_kb" -lt $((min_gb * 1024 * 1024)) ]; then
    reason="only $((avail_kb / 1024 / 1024)) GiB RAM available (threshold ${min_gb} GiB)"
  else
    cores=$(nproc 2>/dev/null || echo 1)
    load=$(cut -d' ' -f1 /proc/loadavg 2>/dev/null || echo 0)
    if awk -v l="$load" -v c="$cores" 'BEGIN{exit !(l > c)}'; then
      reason="load average $load exceeds $cores cores"
    fi
  fi
fi
[ -n "$reason" ] || exit 0

cat >&2 <<EOF
Blocked: heavy local build on a constrained machine ($reason).
Run it on the KERN fleet instead (load the kern-offload skill for details):

  kern exec --artifact <output-dir> --pull <local-dir> -- $cmd

Shell syntax (&&, pipes) needs --run '...'. Android APKs: --artifact app/build/outputs.
Web apps the user should open: kern exec --run 'npm ci && npm run build' --serve dist
(prints a shared live URL). Dev servers: --expose <port>, bound to 127.0.0.1.
Older kern without --run (kern exec --help): use --workflow-file, see the skill.
If kern exec itself fails (auth, no runner, offline), report that to the user.
Prefix KERN_LOCAL=1 only when the user explicitly asked to build locally.
EOF
exit 2
