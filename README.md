# JattTube

YouTube on the centre screen of a BMW with iDrive 8 (iDrive 7 too), for the
[MGU Store](https://github.com/robertnisipeanu/mgu-store).

- **Full video & controls (parked or in motion):** full-screen video for passengers, with search, a queue and controls.
- **Autoplay:** when the queue ends, YouTube's mix for the last video goes on by itself. Settings → **Autoplay** turns it off.
- **Sound by itself:** the video's sound comes out of the car's own player when a video plays, without Bluetooth, CarPlay
  or a trip to the car's audio menu. It takes over from whatever plays, CarPlay and Bluetooth too. **Sound: On/Off** in the player is the only switch.
- **Home:** sign in to YouTube once and it shows your recommended videos, like the YouTube app. Without signing in everything else works the same.
- **Phone as the remote:** scan the QR code with the phone's camera and pick videos on the page that opens. The phone's own
  YouTube app works too, with a TV code.

| | |
|---|---|
| ![Playing, with the controls](docs/playing.png) | ![Search results](docs/results.png) |
| ![Picture size Fill](docs/fill.png) | ![While driving](docs/driving.png) |
| ![Queue](docs/queue.png) | ![What a setting does](docs/help.png) |

The pictures are made on a computer by the car's renderer at 2880 x 960, with made-up videos.

## Picture size

A normal video is 16:9 and the screen is much wider. **Size** (tap the video) switches between:

- **Fit**: the whole picture, black at the sides
- **Zoom**: a third larger; takes the black bars off most films
- **Fill**: reaches both sides, cuts off the top and bottom

## Home: your recommended videos

1. JattTube → **Home** → **Sign in to YouTube**.
2. Scan the QR code with any phone and approve it. Google calls JattTube "YouTube on TV" there, because it signs in the way a TV does.
3. No scan? Open the address on the screen on any phone or computer and type the code. **Get a new code** makes another one.

The videos then show by themselves, and Home is the first page from the next start on. JattTube uses the sign-in for this page only:
searches and videos stay without an account, so what is watched in the car does not change the recommendations.
There are no Subscriptions, Watch later, History or playlists.

The sign-in is kept in one file on the car that only the player can read (`/var/opt/kk-tubed/state/account.json`). It is never in
this repository, the log or the app. **Sign out** on Home (tap twice) deletes it and tells Google to end it. Without internet at that
moment, or with the car out of reach, end it at [myaccount.google.com/permissions](https://myaccount.google.com/permissions).

![Signing in](docs/signin.png)

## Hide car bars (iDrive 8 only)

Settings → **Hide car bars** (on from the start, like Picture size **Fill**; the **?** beside it explains it) gives a playing video the whole screen, over the
car's top bar (time, phone) and the climate bar. Tap the middle of the video and they come back with the controls, for five
seconds. A pause or another page brings them back too. The top and bottom edges stay the car's own even while they are
covered: a tap there goes to the car, and the bars come back. On iDrive 7 a playing video always has the whole screen.

![The whole screen](docs/whole.png)

## Install

The car needs the MGU Store on it. The rest happens on its screen:

1. Only while this repository is private, let the Store read it: on github.com install the
   [mgu-store GitHub App](https://github.com/apps/mgu-store) for this repository only. In the Store open
   Settings → **Accounts** → **Sign in with GitHub** and scan the code.
2. **Sources → Add source**: type this repository's name the way the top of its GitHub page shows it
   (`owner/JattTube`) and choose **Branch**, `main`.
3. Install **JattTube**. The player, the renderer and Python come along if they are missing.
4. Restart the head unit.
5. Internet: turn on the phone's hotspot, then in the Store Settings → **Wi-Fi** and pick the phone. On an iPhone turn
   on **Maximize Compatibility** in Personal Hotspot if the car does not find it.

Use a phone: JattTube → **Phone** shows a QR code. Scan it with the camera of the phone that gives the car its internet
and tap the link: search, tap a video, and it plays in the car. If the car has its own Wi-Fi hotspot running, a phone on that
can scan the second code. **Disconnect all phones** makes every code scanned so far useless.

Any other phone, wherever its internet comes from: the TV code beside it.

1. Open the YouTube app and go to Settings → **Watch on TV** → **Enter TV code**.
2. After that one time, the car shows up as **BMW** when you tap Cast.

## Passenger / In-Motion Mode

Video playback and on-screen search stay active whether parked or in motion so passengers can browse and watch without interruption (`apps/kk_tube/gate.js`, `native/tubed/gate.go`).

## If something does not work

- **Videos stopped playing:** YouTube changes often. JattTube → Settings → **Update YouTube support** gets the newest
  yt-dlp.
- **"YouTube asks this connection to sign in":** YouTube does this to some networks. JattTube
  asks in three ways and tries again twice by itself; if that fails too, turn the phone's airplane mode on and off (a new
  address), or try later.
- **The internet drops:** the song waits and goes on where it was, for up to about four minutes; after that press play.
- **Anything else (no search results, no code):** Settings → **Connection check** tries each step and says which one fails.
- **No sound:** the video says why at its top, and asks the car again by itself. In the first 3 minutes after the screen starts it
  waits on purpose. Settings → **Sound check** has the whole story for a photo.
- **The QR code says the Store's page is on:** the Store's own phone page uses the same door. Turn it off in the Store.
- **Home says something went wrong:** Settings → **Connection check** has a line "YouTube account". An account with its watch history
  turned off gets no recommendations from YouTube.
- **Lips and voice do not match:** Settings, **Sound and picture timing**. It changes at once, while a video plays.
- **The picture gets less sharp:** the connection is weak; it goes back up by itself. 1080p takes about 5 Mbit/s.
- Live streams and videos that need a signed-in account do not play.

## State

Tested on a computer:

- with the real YouTube: search, previews, the TV code, and a stand-in phone that linked, sent a video and set the volume
- with local clips: playing, seeking, the queue, and the picture stopping when the car moves
- the app on the car's Node version, and both parts installed by the Store's own code into a test folder

- a real YouTube video from start to finish with picture and sound, and autoplay choosing the next one
- the connection dropping, slowing and being refused in the middle of a video, and the player's workers being killed

- the sound against a stand-in for the car's player (`tests/fakecar.js`), and the QR code read from a screenshot and used in
  a phone's browser

- signing in against the real YouTube up to the code, and reading its real pages for TVs; the rest against a stand-in

**Not tested:** approving a sign-in with a real account, and anything in a car, above all the sound output and how fast the head unit decodes.

## What it does in the car

- `kk-tubed` runs as its own user. A small part of it stays root, for two things only: asking the car's player to play a sound
  file (`carsound.js`), and opening the phone page's door in the firewall (`rootside.go`).
- That door is TCP port 8470, for the phone whose hotspot the car uses, and 8472 for phones on the car's own Wi-Fi. It is there
  from the first look at the Phone page on, while JattTube is in use. The page wants the key that is in the QR code. It is plain
  http, as there is no certificate for a car: others on the same Wi-Fi could read along.
- While a video plays the car's sound is JattTube's, so the radio, CarPlay or Bluetooth stops. When one of them takes the sound back
  within four seconds, JattTube takes it again (three times at most); later it was somebody's choice, and the video pauses.

## Parts

| Folder | What |
|---|---|
| `apps/kk_tube` | the car's screens |
| `native/tubed` | the player, `kk-tubed` (Go; finds videos with one short request, else with yt-dlp; decodes with FFmpeg) |
| `native/tool` | the player as the Store installs it; `native/build.sh` makes its programs |
| `kit` | the app kit of [idrive7-apps](https://github.com/cauliflowermossgrape/idrive7-apps) (MIT), with video and full screen added |
| `tests` | `gate_test.js`, `app_test.js`, `theme_test.js`, `store_test.js`, `screen.js` (screenshots) |

```bash
mkdir -p oap-sdk && echo 'module.exports={}' > oap-sdk/index.js && echo '{"name":"oap-sdk","version":"24.10.0"}' > oap-sdk/package.json
python3 kit/tools/build.py kk_tube && node tests/gate_test.js && node tests/app_test.js && node tests/theme_test.js
python3 tests/resolver_test.py
cd native/tubed && KK_FFMPEG=$PWD/../tool/kk-ffmpeg go test .    # without KK_FFMPEG the playing tests are skipped
```

After a change in `native/tubed`, run `native/build.sh go` and commit `native/tool`: the car runs the program there, not
the source. Raise the version in `native/tool/component.json`, `native/tubed/main.go` and `apps/kk_tube/app.json`
(also its `requires`): the same number everywhere, JattTube has one version.

BMW's oap-sdk is not in this repository; the head unit uses its own. Not connected with YouTube, Google or BMW.
Licences of the programs in `native/tool`: `native/tool/licenses/NOTICE.txt`.

## License

Copyright (c) 2026 jsktut and KKJatt. JattTube's code is under the [PolyForm Strict License 1.0.0](LICENSE).

These parts keep their own licenses:

1. `kit`: MIT, see [kit/LICENSE](kit/LICENSE). Its `kit/emu/wasm` and `kit/emu/web/gfx` are GPL-3.0-or-later, see [kit/emu/LICENSE](kit/emu/LICENSE).
2. `native/gpu` and the `kk-gpu` program made from it: GPL-3.0-or-later, see [native/gpu/LICENSE](native/gpu/LICENSE), as it has parts of FFmpeg (LGPL) in it.
3. The other programs in `native/tool`: see [NOTICE.txt](native/tool/licenses/NOTICE.txt).
