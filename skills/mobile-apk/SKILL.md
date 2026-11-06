---
name: mobile-apk
description: Invoke when the scope is an Android APK, an app package, or a mobile API surface.
---

# Android APK

Static first, device second. Everything here is read-only until the pinning section.

Decode in one shot with the arsenal pipeline (apktool + jadx + gitleaks, artifacts
under the run dir): `arsenal apk <file.apk>`. Reach for the raw tools when the
pipeline's fixed order does not fit.

## Decode

```sh
apktool d -f -o out app.apk          # manifest, resources, smali
jadx -d out/jadx --no-res app.apk    # Java view, no resources copied again
apkid app.apk                        # packer, compiler, anti-debug/pinning libs
```

- `apkid` is the triage gate: a packer, `frida` or pinning hit changes the plan
  (unpack or go runtime-only) before you read a line of code.
- Keep the decoded tree. Re-decoding after a rebuild loses resource IDs.
- `--no-res` on jadx matters: apktool already owns `res/`.

## Manifest and components

```sh
grep -nE 'android:exported="(true|false)"' out/AndroidManifest.xml
grep -nE '<data android:(scheme|host|pathPrefix|pathPattern)' out/AndroidManifest.xml
grep -nE 'android:(permission|protectionLevel|grantUriPermissions)' out/AndroidManifest.xml
```

Every `exported="true"` without a signature `permission` is an entry point. An
intent filter makes a component externally reachable even when `exported` is
absent — Android 12 only made the flag mandatory, it did not close the intent.
A provider with `grantUriPermissions="true"` hands out readable URIs; also read
its `readPermission` before you assume `content query` will answer.

## Deep links

`adb shell pm get-app-links <pkg>` and `adb shell dumpsys package <pkg>` show the
verified hosts. Exercise a link with the browser intent, not a raw component start:

```sh
adb shell am start -W -a android.intent.action.VIEW -d '<scheme>://<host>/<path>?<q>'
```

- `-W` waits, so the launch result is real; `Warning: Activity not started` means
  the intent went to the already-running instance, not that it was ignored.
- Try the parameter set from the manifest, then append extras the code reads
  (`--es`, `--ei`) only after you have seen it in jadx.
- `adb logcat -d | grep -i <pkg>` catches the crash/`FileUriExposed` that a silent
  launch leaves behind.

Component calls (exported only):

```sh
adb shell am start -n <pkg>/<activity> --es <k> <v>
adb shell am startservice -n <pkg>/<service>
adb shell am broadcast -n <pkg>/<receiver> -a <action>
adb shell content query --uri content://<authority>/<path>
```

`adb`, `apksigner` and `zipalign` ship in the image, so device work needs only a
connected device or emulator.

## Secrets

```sh
gitleaks dir out -v
trufflehog filesystem out --json
```

Then the mobile-specific spots gitleaks will not rank: `res/values/strings.xml`,
`assets/`, `google-services.json`, `network_security_config.xml`, Firebase URLs,
`ContentProvider` authorities, and BuildConfig constants in `out/jadx`.
`grep -rnE '(api[_-]?key|secret|token|Bearer)["'\'' :=]'` is the cheap second pass.

## Certificate pinning

Detect, then bypass at runtime; static patching is the fallback.

```sh
objection -g <pkg> explore            # then: android sslpinning disable
frida-ps -U                           # confirm the device and process name
frida -U -f <pkg> -l unpin.js --no-pause
```

- `objection`'s `android sslpinning disable` covers OkHttp `CertificatePinner`,
  TrustManager and common pinning libs in one shot.
- Frida needs a matching `frida-server` on the device, same ABI
  (`adb shell getprop ro.product.cpu.abi`) and root; the server download is external.
- Only patch `res/xml/network_security_config.xml` when the pin is config-based —
  and note that a rebuild changes the APK signature, which kills Play Integrity and
  any signature-bound feature. Repack path:
  `apktool b out -o patched.apk`, then `zipalign -p 4` and `apksigner sign`
  (both in the image); `keytool` from the JRE makes the throwaway keystore.
- A pin bypass is proven by the intercepted request in the proxy, not by the
  absence of an exception.

## Runtime notes

- `adb shell run-as <pkg>` only on debuggable builds; otherwise root (Magisk) or a
  `frida-server` as root.
- `objection patchapk` is the offline alternative when the device cannot be rooted;
  it rewrites and re-signs the APK with frida-gadget (same signature caveat); the
  SDK tools it needs are already present.
- Pull app data only through a root shell: `adb shell su -c 'tar -C /data/data/<pkg> -cf - .' > backup.tar`.

## Traps

- Exported ≠ reachable: a signature permission still blocks you without the signer.
- A deep link that opens the app but ignores the path is often routed client-side;
  follow it in jadx before calling it a bug.
- Pinning disabled globally can hide a second pin in a native library (`.so` under
  `lib/`) — `apkid` flags the common ones; check `strings lib/*/*.so | grep -i pin`.

## Smoke path

```sh
apktool d -f -o /tmp/apk-skill <file.apk> && apkid <file.apk>
jadx -d /tmp/apk-skill/jadx --no-res <file.apk>
gitleaks dir /tmp/apk-skill -v
```
