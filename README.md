# CrabGPT for WhatsApp

**Setting up a Linux host from Git?** Follow [LINUX.md](LINUX.md) for the Intel N100 build, local voice test, systemd service and WhatsApp handoff. Run `./bridge doctor` from this folder to check local dependencies offline.

In the pinned **ChatGPT** group, type a question or send a voice note up to three minutes long. Replies start with 🦀. Say “reset this chat” to clear recent context. Your saved files stay on the host. It starts in private mode. Keep it solo for private sessions and reminders.

In **Message yourself**, use `/gpt` before each question and `/gpt reset` to clear that conversation. Ordinary self-chat notes are ignored. Clearing context leaves messages in WhatsApp.

## Local conversation history

With `CRAB_TRANSCRIPTS=1`, CrabGPT saves new ordinary exchanges in the private SQLite file `.state/mailbox.db` until cleared. It stores accepted text, voice transcripts, file references, replies, clarification questions and tool results. Voice audio is transient. Skipped messages, coding sessions, administrative changes and independent jobs stay outside this transcript. Old WhatsApp messages are never imported. Without this setting, the default is five exchanges in memory until restart or 30 minutes of inactivity.

- The planner and answer model use up to 12,000 tokens of recent exchanges, a rolling summary and relevant older matches. When that window fills, CrabGPT asks the configured model to summarize older exchanges. This uses additional model allowance. The original text stays on the host. Summaries can miss details.
- Ask a follow-up normally or use `/recall Orchid` to find matching excerpts locally. In Message yourself use `/gpt /recall Orchid`. Every participant in a shared group can retrieve the current activation’s exchanges. Each account, chat, private thread and group activation has a separate history.
- Only the linked owner can clear the current shared transcript with a fresh `/reset` message. In Message yourself use `/gpt reset`. Reset deletes the transcript and summary. New exchanges continue to be saved. Turning a group off and back on gives it a fresh history and leaves the previous archive on the host.
- From the installation directory, `./bridge transcript` lists local chat identifiers, counts and last activity. Run `./bridge transcript CHAT_ID` with a listed identifier to print the full history as JSON Lines. The archive is readable by the host account and outside the JavaScript workspace.

## Multiplayer groups

Send **/crab on** as a fresh text message in any WhatsApp group, including the original private group. Only the linked account can turn it on or off. The bridge announces activation to everyone. It responds to all participants in that group. Start a message or caption with **@** to skip CrabGPT entirely. A skipped message does not enter the queue, receive reactions or become model context.

With local transcripts enabled, use WhatsApp Reply on a user message, saved file or CrabGPT answer to target it with text or a voice note. The bridge looks up the message ID within this activation and ignores quoted text and media links supplied by the sender. Older uploads can also match a saved file by checksum. When there is only one PDF, “this PDF” or “这张 PDF” can refer to it without an ID. In Message yourself, use Reply with a `/gpt` text message.

- All participants can chat, ask for web searches and research, send photos or voice notes, and read, create or download that group’s files. The bridge uses the linked account’s model allowance. Supported content goes to OpenAI. Members share a short conversation history and a workspace on the host. Anyone in the group can request files from the current activation.
- The bridge keeps each group separate. Private notes, private files, sessions, reminders, model settings and host controls stay out of multiplayer, even for the owner. The original group's private deliveries pause while multiplayer is enabled. JavaScript is disabled unless the host sets `CRAB_RUN_WORKSPACE` to the current activation's workspace directory name. This grants every participant access to the runner through typed requests and `/run`. Turning the group off and back on clears that permission.
- **/crab off** stops that group, cancels its pending work and drops unsent multiplayer replies. Re-enabling starts with fresh context and a new workspace. Old files remain on the host. Repeating **/crab on** while already on preserves the current workspace. Group settings survive restarts.
- In the original group, return to sole membership and send **/crab private** to resume private chat. WhatsApp may expose existing messages when people join, so use a separate group for shared conversations if the original contains sensitive information.

## Airplane mode

Send **I’ll be on airplane for 4 hours** or **Airplane mode for 90 minutes** in a connected group. In Message yourself, put `/gpt` first. Use a new text message from the linked account. The timer applies across the account, including multiplayer groups. Check **airplane mode status** or say **airplane mode off** to end early. The timer survives restarts.

While active, the bridge gives the planner and answer model the [WhatsApp text preference skill](skills/whatsapp-text-first/SKILL.md). It encourages compact text tables, descriptions, copyable drafts and inline research findings. You can still ask for an actual image, report or download. Files and photos go through normal delivery immediately. Nothing accumulates for release when the timer expires. The skill is embedded at build time and applies only to bridge requests. It leaves the host’s global settings and coding sessions alone.

## Just ask in ordinary chat

| What to send | What the bridge does |
| --- | --- |
| “Search the web for the latest NASA news” or paste a public URL | Search or read public web pages. |
| “Remember that I prefer metric units” or “Turn on memory” | Save a preference or turn on local conversation history. |
| “List models” then “Use model 2” | Change the model for ordinary chat. |
| “Remove the background” with a photo | Return an edited image. |
| “Make an Excel travel budget” | Generate a spreadsheet and attach it here. |
| “Summarize file #4” or “Compare fares.csv with budget.xlsx” | Read previously saved files. |
| “Show my files” then “Send me file #3” | Find a saved attachment and download the original. |
| “Use JavaScript to total the fare column of fares.csv” | Run a bounded calculation on the selected file. |
| “Do deep research on battery recycling in Europe” | Start a background report. Say “research status” or “cancel research”. |

Say “back to ordinary chat” to leave a selected coding session. In a coding session, ordinary messages still go to that session. The commands below remain optional shortcuts. In ordinary chat, common controls are recognized locally. Other free-form messages can use an additional model request to choose the action, which adds some latency and usage. This step receives your current words, attachment status and relevant chat history when transcripts are enabled. A later step reads the files needed for the request. Review the result when a request could be interpreted in more than one way.

## Threads and background work

Say “New thread Travel”, “Show threads”, “Switch to thread 2” or “Back to main chat” in ordinary group chat. Replying to a tracked main-chat message opens a separate thread seeded by its quoted text. Replying again to the same message returns to that thread. Replies to messages in named threads switch back to their thread. The selection stays active until you switch. Thread names and the selection persist. Message references expire after 30 days. When WhatsApp omits the quote or a reference has expired, switch by number.

Each thread has separate conversation context, model selection, notes and memory settings. All threads in the same private group share files, jobs and reminders. A thread is a way to organize conversation, with no additional file access boundary.

- Ask normally. Ordinary model requests, web lookups, media, documents and code run in the background automatically. Three requests can run concurrently, with an extra slot for short text. Each gets up to 12 minutes once started. Up to 32 more can wait. Job controls, thread switching and common local commands stay available while workers are busy.
- “Show jobs”, “Job status 2” and “Cancel job 2” work even during a coding session. Cancelling stops pending work and suppresses late replies. Files already saved remain available. A restart marks interrupted ordinary requests for review to avoid repeating side effects.
- With local transcripts enabled, ordinary requests in the same chat and thread run in order so follow-ups see the preceding reply. Other chats and independent jobs can run concurrently. Without local transcripts, ordinary replies can arrive out of order.
- For a standalone job, say “In the background, compare train routes from Lisbon to Porto”. These jobs and deep research use a separate queue with up to three workers and a 12-minute limit each. They can answer questions, research the public web, read named documents, and create files or images. They cannot run JavaScript or change bridge settings. Unfinished standalone jobs may restart from the beginning and use additional model allowance.
- The bridge reacts to the original sender’s message in an enabled group. 👀 means received, ⏳ queued, ⚙️ working, 🔎 searching, 🎨 generating an image, 📄 creating a document, 🔄 retrying, ✅ delivered to WhatsApp, ⚠️ needs attention and 🛑 stopped. The most recent reaction replaces earlier ones. Fast jobs can skip intermediate reactions. A check mark records WhatsApp's acknowledgement, independent of whether you have read the answer.

## Delivery and service health

- After the bridge receives an eligible message, it saves it in a local SQLite queue and deduplicates by account, chat and message ID. Text and attachment replies retry after interruptions, reusing the same ID. The bridge checks the account and conversation mode before sending. Private group deliveries also require sole membership. WhatsApp may still deliver duplicates or drop messages. Messages first received more than five minutes after their timestamp are excluded. An interrupted foreground operation prompts a notice instead of automatic re-execution.
- The private file `.state/mailbox.db` holds pending messages, media references, unsent replies and active job prompts. Incoming bodies are cleared when a response is queued. Acknowledged outgoing payloads are removed. Finished job prompts are cleared. Tracking IDs and completed job metadata are pruned after 30 days. Pending deliveries remain until acknowledged. These records are separate from the optional chat memory.
- Ask “What’s running?” in the private group to see the current thread or coding session, active jobs, next scheduled task and any airplane mode timer. This works while the model is busy.
- Type “Bridge health” for connection status, uptime, local model sign-in, jobs, delivery backlog and updates. The bridge periodically checks sign-in and delivery errors, and reports recovery after sustained disconnection. It cannot notify you through WhatsApp while disconnected. The supplied launchd and systemd services restart the bridge after a crash.

## Applying a local update

Run `./Stage.command` on the bridge host to test and build a local update with Go and a C compiler. The script saves the candidate and its SHA-256 digest under `.state/release/`.

In ordinary chat, type “Check bridge update” and then “Apply bridge update” as a fresh, standalone text message. No media, quotes or extra arguments are accepted. The bridge checks local ownership, permissions, checksum, Go application identity and target platform. It waits for you to retry if work is active. It preserves the previous executable as `bridge.previous` and starts the replacement with the saved queue. Check “Bridge health” after reconnecting. The checksum detects corruption. Anyone who can write to the private staging folder is trusted, so keep it under your control. The bridge never installs software from a chat attachment or URL. To recover manually on the host, stop the service, restore the previous executable and start the service again.

## Scheduled tasks and proactive messages

In ordinary chat, send a separate message describing what to send and when. The bridge confirms with a task number, the next run and its time zone. Check that confirmation before relying on the schedule. A general chat answer alone does not create a task.

| Example | Result |
| --- | --- |
| “Remind me in 20 minutes to stretch” | A one-time local reminder. |
| “Remind me every weekday at 8 AM to check my calendar” | A recurring reminder. The bridge does not open your calendar. |
| “Every Monday at 9 AM Lisbon time, give me a Portuguese exercise” | A fresh standalone model response. |
| “Every weekday at 7 AM New York time, send me the Newark weather forecast” | A scheduled public web briefing with source links. |
| “Every 30 minutes until 5 PM New York time today, check the public airport status and alert me if Newark has a ground stop” | A conditional web check. It sends an alert on the first verified match, then waits for a negative check before alerting again. |
| “Every hour check the listed price of this product at [public URL] and tell me if it changes” | Saves the first verified value quietly, then reports changes with the previous value and source. Wording variations can cause false alerts. |
| “Show my tasks”, “pause task 2”, “resume task 2”, “cancel task 2” | Inspect or change a task. Cancel and recreate a task to change its timing. |

- Tasks send messages in this same one-person WhatsApp group without waiting for another question. The bridge rechecks the linked account, group identity and sole membership before processing and sending. It never addresses other people. Phone banners and sounds depend on WhatsApp and your phone settings. A linked device sending as you may not produce a phone notification.
- Keep the service running and the host awake and online. A background timer checks due tasks every five seconds independently of ordinary chat. After an interruption, an overdue one-time reminder can arrive late. Missed recurring runs are combined into a single catch-up. Expired monitoring schedules stop. Delivery failures are retried with the same message ID. Delivery time and exactly-once delivery are not guaranteed.
- The default is the host’s time zone when created. Specify a city to use a different time zone. Daily, weekday, weekly and monthly rules follow local clock time, skipping nonexistent clock times and missing calendar days. Fixed intervals use elapsed minutes. The minimum interval is one minute for reminders and 15 minutes for model tasks. Specify an end time to limit recurring checks.
- Plain reminders run locally. More complex wording can use the model to interpret the schedule. Scheduled text prompts, web briefings and watches use the model selected at creation and count toward its usage limits. They receive the task and the current time. They cannot read the chat workspace, run JavaScript, access coding sessions, change schedules or access private accounts. Public lookups may send query terms to search providers. Failed checks are retried and reported after three unsuccessful attempts.
- Schedules and pending notifications are stored privately on the host in `.state/schedules.json`, separately from the files exposed to JavaScript. Chat resets and memory changes leave schedules intact. Use “cancel task 2” to remove a task. Creation and management are available in ordinary chat. The optional `/tasks` shortcut lists tasks even during a coding session.

## Public web search and browsing

- Send `/search latest NASA news` to request a live search with source links.
- Send `/browse https://www.iana.org/help/example-domains` to summarize a page. Add a question after the URL to focus the answer.
- Both commands work while a Codex session is selected. The bridge runs those lookups separately without sending session history or switching the selected thread.
- In ordinary chat, you can also ask a current question or paste a public link directly. In Message yourself, put `/gpt` first.
- Search uses the hosted web tool with your existing ChatGPT sign-in. Queries and URLs can be sent to search providers. Use public links without sensitive information. The bridge does not use Safari cookies, manage sign-ins, interact with forms or read private mailboxes. Some sites block automated access.

## Private group tools

Say “help” for examples. Use `/chat` to return to ordinary conversation before file follow-ups. Explicit bridge commands are handled separately even during a coding session. Model choices and memory apply to the bridge only.

### Memory and model

- `/remember Use metric units` saves one preference on the host. Use `/memory` to see the list and `/forget 2` to remove one note. Clear earlier chat with `/reset` if it also contains the preference.
- `/memory on` enables conversation history. Without `CRAB_TRANSCRIPTS=1`, this saves only 20 recent ordinary text exchanges. `/memory off` clears history and switches off recording. Explicit notes remain. `/forget all` clears both, switches off persistent history and closes the active file.
- `/reset` clears ordinary history and closes the active file. Saved files remain available. It preserves explicit notes, model choice and the history setting. These controls do not delete messages in WhatsApp, images in the local generation directory or prior coding sessions.
- `/models` shows visible models from the local account or its cached list. Use `/model 2`, `/model MODEL_NAME` or `/model default`. Availability of image and web tools can vary by model.
- The bridge stores settings and legacy history in private local JSON files in .state. These files are readable by your local account. Relevant context and preferences go to OpenAI for replies. There is no sync with ChatGPT app memory.

### Persistent workspace

- The private group has its own local folder under `.state/workspaces/chat-…/` keyed by the linked account and chat. New uploads are in `uploads/` and generated files are in `outputs/`. Files from the earlier layout are still listed and readable. The numbers in the filenames match the WhatsApp file list. Files are local, readable by your local account, and kept until manually removed. They use disk space. Chat resets, history deletion, idle time and restarts leave them in place.
- New uploads and generated files are saved from activation onward, including photos, original generated PNGs, research reports, documents and regular audio and video attachments. Voice notes used as speech input stay transient. View-once media and marked forwards are skipped. The bridge does not import past WhatsApp history.
- Say “show my files” for up to 18 recent matches or ask for files by part of the name. “Send me file #5” returns the original as a document. Use file numbers for old versions with identical names. The newest exact filename match wins. Optional shortcuts include `/files`, `/files budget`, `/download 5` and `/download fares.csv`.
- Upload up to 16 MiB per file. For DOCX, XLSX, CSV, TSV, PDF, PPTX, JSON, Markdown or UTF-8 text, ask a question in the caption or leave it blank for a summary. Up to 80,000 extracted characters per file can go to OpenAI. Encrypted files and macros are unsupported. If `CRAB_TESSDATA` points to a local directory with English and both Chinese Tesseract language packs, the bridge attempts local OCR on up to four PDF pages without text. Check the results against the original. You can also send a page as a photo. Other files can be downloaded or read as bytes.
- Use “close the file” to stop using it as context. Open-file context expires after 30 minutes of inactivity or a restart. A saved file can always be selected again by name or number.
- Ask for Word, Excel, PDF, CSV, Markdown or plain text to receive a WhatsApp attachment. The shortcuts `/doc`, `/sheet`, `/pdf`, `/csv`, `/md` and `/txt` also work. Check generated values before relying on them. Generated spreadsheets contain plain values.

### JavaScript workspace

Ask “Use JavaScript to list my files” or “Use code to total fares.csv and save a summary as totals.xlsx”. Code can read **every saved upload and output from this chat**, including older files you did not name. It can include those contents in its replies or new files. Run only code you trust.

The bridge handles file operations through synchronous functions. JavaScript has no direct access to the host filesystem.

| Function | Behavior |
| --- | --- |
| `workspace.list()` | List files available when the run began, newest first. Each entry has an ID, name, size in bytes and a path within the chat. |
| `workspace.read(3)` | Read file #3 by number, entry, exact name or a path like `uploads/fares.csv`. The latest matching version wins. |
| `workspace.search("Porto")` | Search names and extracted text in up to 90 files, newest first. Results include up to 15 hits. Try “Search my files for Porto”. |
| `workspace.chart("fare.png", [["Train",25],["Bus",17]], "Fares", "bar")` | Create a PNG with a bar or line chart from 1–40 label and number pairs. Try “Make a bar chart from fares.csv”. |
| `workspace.write("summary.txt", text)` | Save a string or Uint8Array to outputs. For XLSX and CSV you can also pass an array of rows, with headers first. |

Each run can request up to 64 MiB of additional reads and create up to eight outputs totaling 16 MiB. Output names must be simple filenames. New files are published only after successful execution. A changed file with the same name gets a new number. Code cannot overwrite or delete previous files. The last successful output is attached to the reply. You can ask for any saved result later.

For example, two consecutive messages can run these operations.

```js
const fares = workspace.read("fares.csv").rows;
const total = fares.slice(1).reduce((sum, row) => sum + Number(row[1]), 0);
workspace.write("totals.xlsx", [["Fare"], [total]]);
```

```js
return workspace.read("outputs/totals.xlsx").rows[1][0];
```

### Code and research

- Ask in a typed message to run JavaScript on one or more files, naming them in the request. The model can write the JavaScript for you. The runner gets selected inputs as read-only copies over standard input. `files` is the input array and `file` is its first entry. Each input has `id`, `name`, `text` and `bytes()`. Spreadsheets also provide `rows` for the first sheet and `sheets` with names and rows. Spreadsheet formulas are read without recalculation. Structured access is limited to 250,000 cells and about 4 MB of encoded rows. Select up to eight files totaling 16 MiB.
- After opening a sheet, try “Run this code: return file.rows.slice(1).length”. If code refers to `file` without naming a file, it uses the open file or the latest saved file.
- Type `/run console.log(6 * 7)` or ask for a calculation in plain language. The model can choose JavaScript for typed requests. Captions, voice and document contents cannot invoke this runner. Deno limits each run to five seconds including downloads. The bridge caps console output and denies direct filesystem, network, subprocess, environment, system and foreign-function permissions.
- Remote imports are off by default. Setting `CRAB_MODULE_CACHE` to an absolute private cache directory enables dynamic imports from npm, JSR and esm.sh, plus standalone calculations in Message yourself with `/gpt`. Try `/run const {parse} = await import("jsr:@std/semver@1.0.8"); return parse("1.2.3").major`. Use only packages you trust. They run with the same permissions as your code. Import hosts can see the requested URLs, so keep private data out of package names and URLs. Installation scripts are disabled.
- `/research Compare two public transit proposals` starts one background report. Use `/research status` or `/research cancel`. The bridge requests two hosted web searches, checks for search activity and links on at least two hosts in each pass, and asks the second pass to cross-check claims. It sends a short excerpt and a Word report, with a text fallback. Check the source links before relying on the conclusions. This custom workflow is separate from ChatGPT’s Deep Research product. It uses the topic alone, may take up to ten minutes and can restart after an interruption.

## Codex sessions

Start in the one-person ChatGPT group. Type commands as standalone text messages. The bridge keeps ordinary chat separate until you select a session.

| Command | What happens |
| --- | --- |
| `/sessions` or `/sessions keyword` | List up to 12 recent local sessions for the current account. Search matches titles. |
| `/use 2` | Connect to the second session in the last list. The numbers stay fixed until the next search. |
| `/new fm1` | Start a session with Auto-review and workspace write access in the existing folder `~/Projects/fm1`. Other direct project folder names work too. |
| “Use Codex auto-review” | Ask Codex to review eligible actions for new tasks in the selected session. |
| “Use manual review” | Request manual review again for future tasks. |
| `/status` | See the selected session, progress and the reviewer requested for the next task. |
| `/history` | Show excerpts from the last three turns. |
| `/stop` | Interrupt the selected session’s active turn, if visible to the server. |
| `/chat` | Leave session mode and stop notifications. Running work continues. |
| `/help` | Show the command list. |

After selection, apart from bridge commands, your text, voice transcripts and photos are submitted to the selected Codex thread. These prompts can run commands and edit project files within that session’s permissions. They become part of its saved history. A follow-up during an active turn can redirect the task. Return with `/chat` before sending unrelated questions. The bridge normally starts in ordinary chat mode. An explicit update can preserve the selected session once.

New sessions created with `/new` use Auto-review. Reconnecting to an existing session with `/use` starts with a manual review preference. To change it, send **Use Codex auto-review** as a fresh standalone text message. Wait for the confirmation before sending a task. The bridge requests [Auto-review](https://learn.chatgpt.com/docs/sandboxing/auto-review) when starting a new turn. Codex can approve or deny eligible requests and can still require your input. Existing approvals stay pending. Workspace rules and sandbox restrictions still apply. An unavailable reviewer or a rejected request does not trigger an automatic retry.

The bridge clears its reviewer preference when you leave a session or restart the service. Codex can retain the last reviewer on that thread for subsequent turns in other clients. To change it back, use **Use manual review** before your next bridge task or check the permission setting in the other client. Global settings stay unchanged.

**One task with Full Access.** Use `/sessions` and `/use` to select an idle, live session already configured for [Full Access](https://learn.chatgpt.com/docs/sandboxing) on the host. Send **Allow everything for** followed by the task as a fresh text message. Review the warning and type **confirm full access** followed by the displayed code in a new message within two minutes. The code is tied to that task and consumed on the first attempt. Other group input, switching sessions or restarting the bridge cancels it. Normal messages cannot submit or steer tasks in a Full Access session.

Full Access can change files outside the project and use the network without asking. The confirmation prevents accidental use. Anyone who controls your WhatsApp account could also read the code. The bridge never grants Full Access or changes the local session’s permissions. The one-task limit applies to the bridge request. The local session retains its own settings after the task finishes.

Once a completed, failed or interrupted task’s reply is in the private delivery queue, the bridge unsubscribes and keeps the session selected. The next task resumes it automatically. Pending approvals and active tasks stay connected. Switching sessions or sending `/chat` releases the previous subscription without interrupting work. Idle selections do not monitor new desktop turns. A new `/new` session stays attached until its first task or until you leave it.

If the desktop reports an active writer, let the task finish and give the server about a minute to unload after the last subscriber leaves. Another client can keep it loaded. See [Codex thread subscriptions](https://learn.chatgpt.com/docs/app-server#unsubscribe-from-a-loaded-thread).

The selected session sends a result or attention notice to the private group. Run `./Review.command` in this folder to attach the Codex terminal to that session for approvals. The bridge never accepts approval requests through WhatsApp. It uses the local app server socket, with no additional network listener. When the desktop app runs a separate server, the background server may see only saved history. Finish any active work in the desktop app before resuming a saved session from WhatsApp. This prevents competing turns.

## Photos in the private group

- Send a photo or screenshot for a description. Include a caption like “Read all the text” or “Translate this into English.” For a follow-up, reply directly to the photo. If WhatsApp omits the original media, resend the photo with the question.
- Ask “Draw a watercolor of the moon over a harbor” or type `/image` followed by a description to request a generated picture. Use a separate text message for generation. It can take a few minutes and uses your ChatGPT image allowance.
- Caption a photo with `/edit Remove the background` or reply directly to a photo with your edit instructions starting with `/edit`. Send `/download` for the original generated PNG.
- Send regular JPEG or PNG photos up to 16 MiB and 32 megapixels. View-once photos and marked forwards are skipped. Photo questions go to OpenAI with the photo, caption and recent text context. Temporary processing copies are removed. The original stays in the chat workspace. Generated originals can remain under `~/.codex/generated_images/` on the host. WhatsApp gets a JPEG copy.

## Running on this Mac

Keep the Mac awake, online and logged in. The service starts automatically at login through `~/Library/LaunchAgents/local.whatsapp-self-chat.plist`. **Stop.command** stops it until the next login or manual start. To disable automatic startup, turn off the background item in macOS Login Items or move that plist out of LaunchAgents while the bridge is stopped.

Open **Restart.command** to reload the installed executable without logging out. The bridge tries to reconnect the selected coding session once. Otherwise it starts in ordinary chat.

Open **Start.command** to start the service or reopen its local setup page in Safari. If linking is needed, use **Settings** (or **⋮**) → **Linked devices** → **Link a device** on your phone. Keep the QR code private. To revoke the linked session, remove this Mac from Linked devices on your phone.

## Privacy and limits

- This is an unofficial linked device. [WhatsApp may restrict automated accounts](https://faq.whatsapp.com/5957850900902049). As a linked device the host can receive other chats. The service skips history downloads.
- Private mode is bound to the original group ID and checks sole membership before processing and replying. Other groups require the linked owner’s explicit activation. The bridge skips marked forwards, edits, stale messages and view-once media.
- Voice processing uses FFmpeg and Whisper locally. Audio passes through memory. The bridge submits photos, transcripts or typed questions and recent context to OpenAI using the local Codex CLI with your ChatGPT sign-in and usage limits. Each ordinary chat request runs in a temporary directory with ephemeral sessions, read-only mode and shell, desktop control and plugins disabled. This context is separate from the ChatGPT app.
- The local page binds to 127.0.0.1. Protect the private .state directory which contains the setup URL, device keys, group ID, saved files, preferences and WhatsApp sync data. Keep this folder out of source control and shared drives.
- If replies stop, check group membership, network, `codex login status`, and .state/errors.log. Logs contain connection and group status without message content. On macOS, open Start.command. On Linux, check the user service log as described in [LINUX.md](LINUX.md).

## Development

Run `go test ./...` for offline tests. The opt-in `SESSION_TEST=1 go test -count=1 -run ^TestSessionLive$ .` uses the signed-in local daemon, creates a test conversation in fm1, runs a simple prompt, interrupts a follow-up and archives that test conversation. Use `LIVE_TEST=1 go test -count=1 ./...` for an extra arithmetic request to OpenAI. Set VOICE_TEST_SAMPLE to whisper.cpp's samples/jfk.wav to test transcription via Opus. For a native build use `CGO_ENABLED=1 go build -trimpath -o bridge.next .`. SQLite requires CGO. Run `./bridge.next doctor` before installing it. See [LINUX.md](LINUX.md) for native installation from a clone.

The bridge allows four concurrent model requests by default, shared across chat, scheduled work and research. Interactive coding sessions run separately. Whisper transcribes one voice note at a time. It uses half the CPU count available to Go, rounded down, with a default minimum of one and maximum of four. The N100 normally gets two Whisper threads. Set `CRAB_MODEL_LIMIT` and `CRAB_VOICE_THREADS` independently from 1 to 16. See [Linux setup](LINUX.md) for tuning and the three-minute voice test.

## License

CrabGPT is available under the [MIT License](LICENSE). The optional whisper.cpp component retains its [own copyright and license](voice/LICENSE).
