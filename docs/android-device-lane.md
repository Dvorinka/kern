# Android device verification lane

The reusable workflow `.github/workflows/android-device-verify.yml` runs an APK
on one serialized `android` runner lane. It owns the whole device lifecycle:
shared lock acquisition, AVD reuse or creation, headless emulator boot, `adb
install`, app launch, optional verification command, screenshot/logcat/process
artifacts, emulator shutdown, and lock release.

Use it for interactive verification after a compile lane has already produced
an APK. It is not a Gradle build workflow; keep compilation on normal
containerized Linux runners and reserve `android` runners for hardware-backed
or host-device verification.

## Runner requirements

Attach the `android` label only to runners that satisfy all of this:

- host executor or equivalent host access (hardware emulators and USB devices
  do not belong inside the normal job container);
- Android SDK with `platform-tools` and `emulator`;
- `ANDROID_HOME` or `ANDROID_SDK_ROOT` exported in the runner environment, or
  an SDK at one of the probed roots: `/c/Android` (Git Bash view of `C:\Android`),
  `%LOCALAPPDATA%/Android/Sdk`, `$HOME/Android/Sdk`, `/opt/android-sdk`, or
  `/opt/kern/work/_android-sdk`;
- hardware virtualization enabled for emulator use;
- for automatic AVD creation, Android cmdline-tools plus the requested system
  image installed. Pre-creating an AVD is also valid.

The workflow checks these prerequisites and fails with the missing piece rather
than guessing. On Windows host runners, Git Bash supplies the POSIX shell layer;
KERN gives every job an isolated HOME, so either set `ANDROID_HOME` in the runner
service environment or keep the SDK under one of the probed roots. Windows
cmdline-tools batch files are invoked with `cygpath -w` and `cmd.exe //c` so Git
Bash path conversion does not mangle the `/c` switch.

## Serialization

`runs-on: [self-hosted, android]` selects the lane. Inside the runner, the
workflow takes `$GITHUB_WORKSPACE/../../_android-device.lock` (or
`ANDROID_DEVICE_LOCK_DIR` when set). This is a host-shared mkdir lock covering
the single emulator/device resource even when two projects call the lane at
the same time. A background heartbeat keeps the owner marked alive while the job
runs; if the heartbeat stops for one hour, the lock is treated as stale.
The heartbeat runs detached from the step's stdout/stderr so the acquire step
can close its output pipe and return immediately. Cleanup always stops the
heartbeat and releases the lock.

Set `device_serial` to target an attached physical device or an already
running emulator instead of cold-booting the AVD. The default is deliberately
one device per host. If a runner has multiple
independent devices, do not label them all `android` behind the same lock;
give each a distinct label and copy of the workflow inputs, or document a
separate `ANDROID_DEVICE_LOCK_DIR` per device.

## Inputs

| Input | Default | Meaning |
| --- | --- | --- |
| `apk_path` | required | APK path in the caller workspace, or an absolute host path |
| `package_name` | required | Android application id |
| `activity` | empty | fully qualified activity; empty uses launcher activity |
| `avd_name` | empty | AVD to reuse or create; empty reuses the first existing AVD, else creates `kern-ci` |
| `system_image` | `system-images;android-35;google_apis;x86_64` | image for AVD creation; the device profile is probed from `avdmanager list device -c` instead of hardcoding `pixel_6` |
| `boot_timeout_seconds` | `180` | emulator boot timeout |
| `verify_command` | empty | optional bash command after launch; `adb` is on `PATH` |
| `artifact_prefix` | `android-device-verify` | artifact name |
| `apk_artifact` | empty | optional artifact to download before verification |
| `device_serial` | empty | existing adb device serial; empty boots the emulator |

## Caller example

```yaml
name: Android CI
on: push

jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v4
      - run: ./gradlew assembleDebug
      - uses: actions/upload-artifact@v7
        with:
          name: app-debug-apk
          path: app/build/outputs/apk/debug/app-debug.apk

  verify:
    needs: build
    uses: Dvorinka/kern/.github/workflows/android-device-verify.yml@master
    with:
      apk_artifact: app-debug-apk
      apk_path: .android-verify-input/app-debug.apk
      package_name: dev.example.app
      verify_command: |
        adb shell input keyevent KEYCODE_WAKEUP
        adb shell am start -n dev.example.app/.MainActivity
```

Set `apk_artifact` when the APK came from an earlier compile job; the lane
downloads it into `.android-verify-input` before validation. Leave it empty
when `apk_path` already exists in the workspace or on the host.

Artifacts contain `screen.png`, `logcat.txt`, `processes.txt`, and
`emulator.log` under the `android-device-verify` artifact.
