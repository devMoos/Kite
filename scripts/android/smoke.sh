#!/usr/bin/env bash
# Installs the app on the running emulator, connects it to a Kite server on
# the build machine (10.0.2.2 from inside the emulator) and saves a
# screenshot of every step. Used by .github/workflows/android.yml.
#
#   scripts/android/smoke.sh <apk> <api key of the test server> <out dir>
set -euo pipefail
apk="$1"; key="$2"; out="$3"
mkdir -p "$out"
shot() { adb exec-out screencap -p > "$out/$1.png"; echo "saved $1"; }

adb install -r "$apk"
adb shell pm grant dev.kite.app android.permission.POST_NOTIFICATIONS || true
adb shell am start -W -n dev.kite.app/.MainActivity
sleep 8
shot 1-setup

# an address that is no Kite is refused with words, not a crash
adb shell input text "http://10.0.2.2:9"
adb shell input keyevent 66
sleep 12
shot 2-refused
for _ in $(seq 20); do adb shell input keyevent 67; done

adb shell input text "http://10.0.2.2:7878"
adb shell input keyevent 66
sleep 25
shot 3-signin

# the server has no accounts, so the page asks for an API key and has the field focused
adb shell input text "$key"
adb shell input keyevent 66
sleep 20
shot 4-dashboard

# close the keyboard, then the film a new installation opens with
adb shell input keyevent 4
sleep 2
adb shell input tap 860 1470
sleep 6
shot 5-home
# a page further in, then the system's back, which must stay in the app
adb shell input tap 60 200
sleep 4
shot 6-menu
adb shell input keyevent 4
sleep 2
adb logcat -d -s AndroidRuntime:E > "$out/crashes.txt" || true
adb shell dumpsys package dev.kite.app | grep -E "versionName|versionCode" > "$out/version.txt" || true
if grep -q "FATAL EXCEPTION" "$out/crashes.txt"; then
  cat "$out/crashes.txt"
  echo "the app crashed"
  exit 1
fi
# the app is still there, and it kept the server and the sign-in
adb shell am start -W -n dev.kite.app/.MainActivity
sleep 10
shot 7-reopened
adb shell pidof dev.kite.app > /dev/null
