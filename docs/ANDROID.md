# Kite for Android

The Android app is the window of a Kite server on your phone. Kite itself, your tasks, keys and files stay on the server (a computer of yours, or one in the cloud: see [CLOUD.md](CLOUD.md)); the app shows that server's dashboard, whole, and adds what a browser tab lacks on a phone.

## Install

1. On the phone, open the [latest release](https://github.com/devmoos/kite/releases/latest) and download `kite-android.apk`.
2. Open the file. Android asks once whether the browser may install apps: allow it for this install.
3. Open **Kite**.

Android 8 or newer. The app is not in Google Play. It updates when you install a newer `kite-android.apk` over it; your server address and sign-in stay.

A release whose file is called `kite-android-debug.apk` was built without the release key (see below). It works, but a later release does not install over it: uninstall it first.

## First run

Enter the address you open the dashboard at, for example `https://kite.example.com`, and tap **Connect**. The app asks the address whether it is a Kite server and keeps it when it is.

- `https://` is required for a server on the internet.
- `http://` is accepted only for `localhost` and the private addresses `192.168.x.x`, `10.x.x.x` and `172.16-31.x.x`, and the app reminds you on each start that anyone on that network can read the traffic. Names such as `something.local` or a Tailscale name need `https://` (Tailscale gives `*.ts.net` names a certificate). A server saved with http for another address is asked for again.

Then the dashboard's own sign-in appears: email and password, an API key, or the code of an invitation (see "Accounts" in [CLOUD.md](CLOUD.md)).

To point the app at another server, press and hold its icon on the home screen and pick **Change server**. The same choice is on the screen the app shows when the server does not answer. Changing the server forgets the sign-in on the phone.

## What it does

| | |
|---|---|
| The dashboard | everything the dashboard does in a browser: start tasks, follow them live, answer approvals and questions, read diffs, settings |
| Files | attach files to a task from the phone; files the dashboard offers are saved to **Downloads** |
| Back | the system's back goes one page back in the dashboard, and leaves the app from the first page |
| Theme | the status and navigation bars take the colour of the dashboard, light or dark |
| Sharing | share text from any app to **Kite**: it becomes the start of a new task |
| Notifications | an approval that waits for you, a task that finished, failed or was put off. A tap opens the task. On a locked screen they say only that Kite has news, not what |

### Notifications

The app uses no push service, so nothing about your tasks passes through a third party. It asks your server itself:

- about every 15 minutes while the app is closed (the shortest period Android gives an app), and once more a minute after you leave it;
- only while you are signed in, and only for what happens after the sign-in.

So a notification can arrive up to a quarter of an hour late, and later still when the phone is in battery saver or has been lying idle for a long time. The dashboard's bell inside the app is always current. Android 13 and newer ask for permission to show notifications when you first sign in.

### Links and other sites

The page's bridge to the app (the sign-in it keeps for notifications, saving files, the bar colours) answers only while the WebView shows your server. A link to another site that you tap opens in a Custom Tab of your browser, with its own address bar. The pages of a single sign-on stay in the app until they lead back to your server.

## What stays on the phone

The server's address, the dashboard's sign-in and the identifiers of notifications already shown. The sign-in is encrypted with a key in the Android Keystore, and the app's data is excluded from backups and device transfers. Nothing else: no task, no file, no model key.

## What is not there

- Kite does not run on the phone. Without a server there is nothing to show.
- No approving from the notification itself: a tap opens the task, where you answer.
- No instant notifications (see above).
- Single sign-on works when the identity provider's page works in an embedded browser; some providers refuse those.

## Building it

```sh
gradle -p android assembleDebug        # Gradle 8.11, JDK 17, the Android SDK with platform 35
gradle -p android lintDebug           # fails on a lint error; known ones are in app/lint-baseline.xml
```

The app is plain Java against the Android framework: no third-party library, no Google Play services. `.github/workflows/android.yml` builds it on every change, installs it on an emulator, connects it to a Kite server started in the same job and keeps screenshots of each step.

### The release key

Android installs an update only over an app with the same signature, so every release must be signed with one key that never changes. The release workflow reads it from two repository secrets:

| Secret | Holds |
|---|---|
| `ANDROID_SIGNING_KEY` | base64 of the private key, PKCS#8 DER |
| `ANDROID_SIGNING_CERT` | base64 of its certificate, PEM |

Make them once and keep a copy somewhere safe: a lost key means everyone has to uninstall and install again.

```sh
openssl req -x509 -newkey rsa:4096 -nodes -days 10950 -subj "/CN=Kite" -keyout key.pem -out cert.pem
openssl pkcs8 -topk8 -nocrypt -inform PEM -outform DER -in key.pem -out key.pk8
base64 -w0 key.pk8  | gh secret set ANDROID_SIGNING_KEY
base64 -w0 cert.pem | gh secret set ANDROID_SIGNING_CERT
```
