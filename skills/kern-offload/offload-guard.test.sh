#!/usr/bin/env bash
# Regression table for offload-guard.sh: expected exit code, command.
set -u
guard="$(dirname "$0")/offload-guard.sh"
fail=0
check() {
  want=$1 mode=$2 cmd=$3
  got=$(printf '{"tool_input":{"command":%s}}' "$(jq -Rn --arg c "$cmd" '$c')" |
    KERN_OFFLOAD=$mode "$guard" 2>/dev/null; echo $?)
  if [ "$got" != "$want" ]; then echo "FAIL want=$want got=$got mode=$mode: $cmd"; fail=1; fi
}
check 2 always './gradlew assembleDebug'
check 2 always 'cd android && ./gradlew :app:assembleRelease --no-daemon'
check 2 always 'android/gradlew test'
check 2 always 'JAVA_HOME=/x ./gradlew build'
check 2 always 'time ./gradlew build'
check 2 always '(cd app; gradle build)'
check 2 always 'mvn -q package'
check 2 always 'cargo build --release'
check 2 always 'docker build -t x .'
check 2 always 'docker buildx build .'
check 2 always 'docker compose -f a.yml build api'
check 2 always 'flutter build apk'
check 0 always './gradlew --stop'
check 0 always './gradlew --version'
check 0 always 'cargo build'
check 0 always 'docker compose up -d'
check 0 always 'grep -r gradle src'
check 0 always 'echo docker build foo'
check 0 always 'cat build.gradle'
check 0 always 'yaml := GeneratedExecWorkflow("./gradlew assembleDebug", nil)'
check 0 always "python3 - <<'PY'
s = run('./gradlew build')
PY"
check 0 always 'npm run build'
check 0 always 'kern exec -- ./gradlew assembleDebug'
check 0 always 'KERN_LOCAL=1 ./gradlew assembleDebug'
check 0 off './gradlew assembleDebug'
[ "$(echo 'not json' | KERN_OFFLOAD=always "$guard" 2>/dev/null; echo $?)" = 0 ] || { echo "FAIL: garbage input must fail open"; fail=1; }
[ $fail = 0 ] && echo "offload-guard: all cases pass"
exit $fail
