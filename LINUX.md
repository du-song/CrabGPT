# Install CrabGPT from Git on Linux

These instructions target an Intel N100 running 64-bit Linux with systemd. Build directly on the target as the user who will run the service. A fresh clone contains source only. Keep the Mac running during preparation, then stop it before linking WhatsApp on Linux.

## Prepare the host

1. Clone the repository to `~/crabgpt`. If already cloned elsewhere, change both paths in `deploy/crabgpt.service` in the installed copy. Run the remaining commands from the repository root. Keep the checkout private to your user.
2. Install Git, a C compiler, Go at least as new as the `go` directive in [go.mod](go.mod), CA certificates, Python 3 with venv, CMake, curl and FFmpeg. On Debian or Ubuntu the supporting packages are `git build-essential ca-certificates python3-venv cmake curl ffmpeg`. Check `go version` and use the [Go Linux amd64 distribution](https://go.dev/doc/install) if the packaged Go is too old. SQLite requires CGO.
3. Install [Codex CLI](https://github.com/openai/codex#installing-and-running-codex) for Linux x86_64 and [Deno 2](https://docs.deno.com/runtime/getting_started/installation/) for Linux x86_64. The service looks in `~/.local/bin`, `~/.deno/bin`, `/usr/local/bin`, `/usr/bin` and `/bin`. A standalone CLI binary avoids a dependency on shell startup files. Sign in as the service user with `codex login` if `codex login status` shows no session. Never put login files in Git.
4. Create any coding projects under `~/Projects`. Sessions on the Mac stay on the Mac. The CLI uses the Linux account’s own local sessions.

```sh
umask 077
chmod 700 .
mkdir -p "$HOME/Projects"
export PATH="$HOME/.local/bin:$HOME/.deno/bin:/usr/local/bin:/usr/bin:/bin:$PATH"
uname -m
go version
codex login status
deno --version
python3 -m venv .venv
.venv/bin/python -m pip install -r requirements.txt
export CGO_ENABLED=1
go mod download
go mod verify
go build -trimpath -o bridge.next .
UPDATE_TEST_BINARY="$PWD/bridge.next" go test -count=1 ./...
go vet ./...
./bridge.next doctor
```

Run each step only after the previous one succeeds. The full test suite uses Python and Deno. Voice helpers can show as unavailable until the next step. Doctor checks local tools without opening the live WhatsApp database. Check sign-in separately.

## Local voice and performance

Start with **four concurrent model requests** and **two Whisper CPU threads**. Most model work happens remotely. A voice request runs FFmpeg and Whisper locally before sending text to the model. Only one transcription runs at once. Voice notes have a 90-second budget for download, waiting and transcription combined.

Build [whisper.cpp v1.8.3](https://github.com/ggml-org/whisper.cpp/tree/v1.8.3) on the N100 and download the multilingual base model. The source checkout, executable and weights are ignored by Git. Skip this step if voice is unnecessary.

```sh
mkdir -p .cache voice
git clone --depth 1 --branch v1.8.3 https://github.com/ggml-org/whisper.cpp.git .cache/whisper
cmake -S .cache/whisper -B .cache/whisper/build -DBUILD_SHARED_LIBS=OFF -DWHISPER_BUILD_TESTS=OFF -DCMAKE_BUILD_TYPE=Release
cmake --build .cache/whisper/build --target whisper-cli -j2
install -m 700 .cache/whisper/build/bin/whisper-cli voice/whisper-cli
sh .cache/whisper/models/download-ggml-model.sh base "$PWD/voice"
./bridge.next doctor
CRAB_VOICE_THREADS=2 VOICE_TEST_SAMPLE=.cache/whisper/samples/jfk.wav go test -v -count=1 -run '^TestVoice$' .
```

The routine benchmark converts the 11-second sample to Opus and times local decoding and transcription. After changing the model, voice processing or time limits, you can also test a three-minute voice note. Both tests run locally without sending messages.

```sh
VOICE_TEST_LONG=1 VOICE_TEST_SAMPLE=.cache/whisper/samples/jfk.wav go test -v -count=1 -run '^TestVoiceLong$' .
```

For sustained CPU pressure, try the smaller multilingual `tiny` model with `CRAB_WHISPER_MODEL` pointing to its absolute path and check accuracy with real notes.

### Optional SenseVoice INT8 backend

The [SenseVoice adapter](voice/sensevoice.py) accepts the same arguments as whisper-cli. It runs locally on Linux, limits itself to the configured CPU count, lowers its scheduling priority and splits long audio at quiet points. Obtain the `sherpa-onnx-sense-voice-zh-en-ja-ko-yue-int8-2024-07-17` package from the [sherpa-onnx model releases](https://github.com/k2-fsa/sherpa-onnx/releases/tag/asr-models). Check the model license and copy `model.int8.onnx`, `tokens.txt` and `LICENSE` into `~/.local/share/crabgpt/sensevoice/`. Keep these files outside the repository.

Run the following from the checkout. The final test uses the sample from the whisper.cpp checkout above. You can also point `VOICE_TEST_SAMPLE` at a local copy of that WAV.

```sh
umask 077
sv="$HOME/.local/share/crabgpt/sensevoice"
python3.12 -m venv "$sv/venv"
"$sv/venv/bin/python" -m pip install --only-binary=:all: numpy==2.6.0 sherpa-onnx==2.0.4
{ printf '#!%s/venv/bin/python -I\n' "$sv"
  cat voice/sensevoice.py
} > "$sv/sensevoice-cli"
chmod 700 "$sv/sensevoice-cli"
export CRAB_WHISPER="$sv/sensevoice-cli"
export CRAB_WHISPER_MODEL="$sv/model.int8.onnx"
export CRAB_VOICE_THREADS=2
VOICE_TEST_SAMPLE=.cache/whisper/samples/jfk.wav go test -v -count=1 -run '^TestVoice$' .
```

Copy the expanded absolute values of `CRAB_WHISPER` and `CRAB_WHISPER_MODEL` and the thread count into the service environment file. Doctor and the voice tests use the legacy Whisper labels for either backend.

For the first install, after tests pass and doctor shows your required features ready, run `mv bridge.next bridge`. For later versions, review changes from Git and follow [Applying a local update](README.md#applying-a-local-update).

## Configure and switch over

The service uses `~/crabgpt` and reads optional settings from `~/.config/crabgpt/environment`. Put one assignment per line. Use absolute paths for `CRAB_CODEX`, `CRAB_PYTHON`, `CRAB_DENO`, `CRAB_FFMPEG`, `CRAB_WHISPER`, `CRAB_WHISPER_MODEL`, `CRAB_PROJECTS_DIR` and `CODEX_HOME` if overriding defaults. Set the same variables in your shell when using doctor or Review.command. Set `TZ` if reminders should use a different time zone from the host.

```ini
TZ=America/New_York
CRAB_MODEL_LIMIT=4
CRAB_VOICE_THREADS=2
```

The example uses New York time. Omit `TZ` to use the host time zone.

Optional features use the same environment file. Review [conversation retention](README.md#local-conversation-history) and [JavaScript permissions](README.md#javascript-workspace) before enabling them.

- `CRAB_TRANSCRIPTS=1` enables local conversation history, summaries, search and reply lookup. Inform group members about retention.
- `CRAB_TESSDATA` points to an absolute directory with `eng.traineddata`, `chi_sim.traineddata` and `chi_tra.traineddata` from [tessdata_fast](https://github.com/tesseract-ocr/tessdata_fast) for local PDF OCR.
- `CRAB_MODULE_CACHE` points to a private absolute cache directory for npm, JSR and esm.sh imports. `CRAB_RUN_WORKSPACE` is the exact directory name of one active group under `.state/workspaces/`. Setting it grants every participant in that activation access to JavaScript and the group's files. Keep both settings unset to disable remote imports and shared code execution.

1. Finish active work on the Mac. Save a list of reminders and preferences you want to recreate. A fresh clone starts with no device keys, login data, messages, workspaces, schedules, group settings and caches. Keep the old private directory backed up securely. Never run two copies of a linked-device database.
2. Stop the Mac bridge with **Stop.command**. Disable its login item before the next Mac login to prevent duplicate replies. Leave it stopped during the Linux test.
3. Install and start the user service on Linux.

```sh
cd "$HOME/crabgpt"
mkdir -p "$HOME/.config/systemd/user"
install -m 600 deploy/crabgpt.service "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
systemctl --user enable --now crabgpt.service
systemctl --user status crabgpt.service
cat .state/setup-url
```

4. Keep that setup URL private. On your computer run `ssh -N -L 127.0.0.1:17439:127.0.0.1:17439 user@n100` with the Linux host’s SSH address. Open the exact URL from Linux on your computer. Use WhatsApp’s Linked devices screen to scan the QR code. Close the tunnel once connected. Keep the setup port bound to loopback.
5. Send `/crab on` in Message yourself or a WhatsApp group from the linked account, then ask a question. Send `/crab off` to stop replies in that chat. In Message yourself or a one-person group, try “Bridge health” and “What’s running?”. Check the displayed zone before recreating reminders. Once satisfied, unlink the former Mac device on your phone.
6. For unattended operation run `loginctl enable-linger "$USER"` on Linux if allowed by its administrator. Verify after a reboot. Inspect logs with `journalctl --user -u crabgpt.service -n 50`. Use `systemctl --user restart crabgpt.service` after changing settings.

For rollback, stop and disable the Linux service with `systemctl --user disable --now crabgpt.service` before starting the Mac again. Relink the Mac if you already removed it.

## Google accounts

Connect Gmail and Google Calendar for each account in the Codex account used by the service. A Gmail connection alone does not grant Calendar access. Use the signed-in Codex app server on the same machine as CrabGPT.

After linking WhatsApp and activating Message yourself or a one-person group, create `.state/google.json` with mode `600`. Set `Owner` to the linked account identifier stored in the local mailbox. You can check it privately on the host with `sqlite3 -readonly .state/mailbox.db 'SELECT DISTINCT account FROM rooms;'`. Keep this file private and outside Git. Use your own email addresses and omit unused accounts.

```json
{
  "Owner": "15550100123@s.whatsapp.net",
  "Default": "primary",
  "Accounts": {
    "primary": "person@example.org",
    "alt": "other@example.org",
    "work": "person@example.com"
  }
}
```

Restart the service and send `/google` in Message yourself or a one-person group with CrabGPT enabled. Try `/gmail` and `/cal tomorrow`. CrabGPT checks available connections when you ask. If you add a missing connection for a configured address, retry the command. Removing the configuration file and restarting disables Google access.

## Managing workspaces

Run these commands from the CrabGPT directory. Listing and preview work while the service runs.

- `./bridge workspaces` lists active, disabled and archived workspaces with their IDs, file sizes and saved turn counts. Older groups may show a generic name until CrabGPT next receives their group information.
- `./bridge workspaces --archived` shows archived workspaces with the date and reason.
- `./bridge transcript WORKSPACE_ID` prints that workspace’s saved exchanges. Keep the output private.
- `./bridge purge --older-than 90d` previews workspaces archived more than 90 days ago. Active and disabled workspaces are excluded.

There is no automatic purge. To permanently remove **all** matching archives, including files, preferences, history, summaries, reminders and job records, review the preview and back up anything you need first. Stop the service with `systemctl --user stop crabgpt.service` so it cannot rewrite the schedules file during cleanup. Run `./bridge purge --older-than 90d --confirm`, then `systemctl --user start crabgpt.service`. This leaves device pairing, Google account settings and WhatsApp messages alone.
