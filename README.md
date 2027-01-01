# CrabGPT for WhatsApp

Ask questions, send voice notes, work with files and create images from WhatsApp. CrabGPT replies from your linked account. Its messages start with 🦀.

**First time here?** Follow the [Linux setup guide](LINUX.md). On a Mac with CrabGPT installed, open `Start.command` and follow the linking instructions. Once connected, open **Message yourself** and send `/crab on`.

This was made to use ChatGPT on a plane free WiFi (official ChatGPT for WhatsApp is EU only atm).  

## Choose where to chat

Send `/crab on` as a new message from the linked account. Send `/crab off` to stop replies in that chat. Both settings survive restarts. Start a message or caption with `@` to skip CrabGPT.

| Where | What you can do |
| --- | --- |
| **Message yourself** | Use all personal tools, including files, reminders, Gmail, Calendar, Codex and host controls. Replies start off. |
| **One-person group** | Use the same tools as Message yourself. Create a group for each project you want to keep separate. |
| **Shared group** | Everyone can ask questions, upload files and manage the group’s reminders, preferences, model and jobs. Personal accounts, Codex and host controls are unavailable. |

Each chat has its own conversation, files, preferences, reminders and jobs. Use WhatsApp **Reply** to refer to an earlier message in the same chat. Upload a file again if you need it in another chat.

Turning off Message yourself stops its queued replies and background jobs. Your saved conversation and files stay in place. Reminders can resume when you turn it back on.

## Try these messages

| To do this | What to send |
| --- | --- |
| Ask about a document | Upload a PDF with “Which dates should I put on my calendar?” |
| Follow up | Use WhatsApp **Reply** on the PDF or answer and ask “What about the cancellation deadline?” |
| Find an older file | “Show my files” then “Send me file #3” |
| Compare files | “Compare fares.csv with budget.xlsx and highlight the differences.” |
| Make a spreadsheet | “Create an Excel budget for a five-day trip to Lisbon.” |
| Read a photo | Send a photo with “Translate this menu into English.” |
| Edit a picture | Caption a photo with `/edit Remove the background`. |
| Create an image | “Draw a watercolor of a harbor at sunrise.” |
| Look something up | “Search for the latest NASA news and include sources.” Or paste a public URL. |
| Get a research report | “Do deep research on battery recycling in Europe.” |

Send a **voice note up to three minutes** instead of typing a question. CrabGPT replies directly to the voice note with the transcript in a block quote, then sends its answer. Everyone in a shared group can see it, even when conversation history is off. With conversation history enabled, you can also reply to a specific message or saved file by voice. If the reference is unclear, name the file or say “Read file number three.”

## How groups work

- **Everyone shares the conversation.** CrabGPT can address you by your WhatsApp display name. If a message omits it, CrabGPT checks the sender’s cached WhatsApp profile. It sends the display name to the model with a group-specific label so it can tell people with the same name apart. When history is enabled, names are saved with messages. Phone numbers and private address-book names aren’t used as speaker names. Start a message or caption with `@` to skip CrabGPT.
- **When someone joins a one-person group**, CrabGPT starts a separate shared conversation. Your solo files, history, settings and reminders stay separate. When you’re alone again, your solo conversation resumes.
- **New members of an existing shared group** can ask for saved files and history from before they joined. Use a new group if you want a clean start.
- **To stop replies**, send `/crab off` from the linked account. This ends shared work and reminders. Turning CrabGPT back on starts fresh for shared groups. Your solo conversation and reminders can resume when you’re alone. Earlier files and transcripts remain on the host.

## Server notifications

CrabGPT always sends server notifications to **Message yourself**, even if replies are off. You’ll get a notice when the service first connects after starting, when a workspace is created, archived or permanently deleted, and when a health issue appears or clears. A brief WhatsApp reconnect does not count as a restart. When you leave a group, one English notice summarizes all its archived workspaces and the total number of saved conversation turns.

Notifications can make a deleted self chat appear again. They leave automatic replies off and do not open a workspace or enter the assistant’s conversation history.

## Deleting and reopening a chat

When CrabGPT receives a WhatsApp deletion event for **Message yourself**, it archives the old workspace, cancels queued replies and jobs, and pauses reminders. Open Message yourself again and send `/crab on` to start fresh. Your WhatsApp link, Google connections and other chats stay in place.

Leaving or deleting a group also archives its workspaces. If you rejoin, send `/crab on` to start fresh. Clearing messages alone keeps the current workspace. Use `/crab off` to pause personal replies without starting over.

Archived history, files and settings stay on the host until you [remove them explicitly](LINUX.md#managing-workspaces).

## Local conversation history

Ask follow-ups in the same chat. With history enabled, CrabGPT remembers conversations across restarts and can look up older exchanges. If an exact detail matters, search for a distinctive phrase.

To reduce repeated processing, CrabGPT can reuse a private, in-memory session for text and voice follow-ups in the same chat. It expires after 24 hours of inactivity. CrabGPT keeps up to three idle sessions, so it may close the least recently used one sooner. Resetting the chat clears it immediately. Saved history remains available after the session expires.

Use `/recall Lisbon` to find past mentions of Lisbon. The linked owner can send `/reset` as a new message to clear the current conversation.

Reset clears CrabGPT’s transcript and summary. New exchanges continue to be saved. WhatsApp messages, saved files and reminders stay in place. With history off, recent context lasts up to five exchanges and expires after 30 minutes of inactivity or a restart.

## Files and photos

Upload files up to **16 MiB each**. Ask a question in the caption or leave it blank for a summary. CrabGPT can read PDFs, Word documents, spreadsheets, presentations, CSV, JSON, Markdown and plain text. Ask for a Word, Excel, PDF, CSV, Markdown or text file to receive a downloadable copy.

- Say “Show my files” or use `/files budget` to filter by name. Use `/download 3` to get a specific version.
- For scans, optional text recognition can read up to four pages without selectable text. Use an unlocked PDF and check names and numbers against the original. If a page is hard to read, send it as a photo.
- Send regular photos and documents directly. CrabGPT skips view-once media and marked forwards.

### JavaScript workspace

Where enabled, type “Total the fare column in fares.csv and make a bar chart.” CrabGPT can choose JavaScript for the calculation. You can also type `/run return 6 * 7`. Voice notes and captions cannot run code.

**Code can read every saved file in that chat.** Enabling this feature for a project group gives every participant access. Use trusted code and packages only. Optional imports support npm, JSR and esm.sh. Import hosts can see requested URLs. Runs have five seconds, including downloads. Turning a shared group off and back on removes its code permission.

## Reminders, preferences and jobs

Use these controls in any active chat. **In a shared group, changes affect everyone.** For example, a reminder you set appears in the group, and another member can pause or cancel it.

| Goal | What to send |
| --- | --- |
| Set a reminder | “Remind me in 20 minutes to stretch.” |
| Get a recurring briefing | “Every weekday at 7 AM New York time, send me the Newark forecast.” |
| Manage reminders | “Show my tasks”, “Pause task 2”, “Resume task 2” or “Cancel task 2” |
| Save a preference | `/remember Use metric units`, then `/memory` to check or `/forget 2` to remove a note |
| Choose a model | `/models` then `/model 2` or `/model default` |
| Manage work | “Show jobs”, “Job status 2” or “Cancel job 2” |

For a longer task, try “In the background, compare train routes from Lisbon to Porto.” For reminders, wait for a task number and check the time zone. Keep the host online. Scheduled tasks cannot open your chat files or private accounts.

## Personal tools

Ask “Bridge health” to check the connection or “What’s running?” to check activity. Use these tools in **Message yourself** or a group where WhatsApp confirms you’re the only member.

### Gmail and Google Calendar

Send `/google` as a new message to see your configured accounts and the default. Add an account after the command to switch for that request.

| Goal | What to send |
| --- | --- |
| Check the inbox | “Check my Gmail” or `/gmail` |
| Search work mail | `/gmail @work is:unread newer_than:7d` |
| Read a result | `/gmail @work 2` opens the second result from that account’s latest list for ten minutes |
| Check a calendar | “What’s on my calendar tomorrow?” or `/cal @alt week` |
| Look up a date | `/cal 2027-05-12` |
| Prepare an email | `/email @work pat@example.org \| Lunch \| Does noon work for you?` |

Check the sender, recipient, subject and message in the preview. **Only typing the exact `/send` command shown in the preview as a new message in the same chat sends the email.** The code expires in five minutes. Use `/cancelmail` or `/cancelmail @work` to discard a preview. Each account supports one pending preview per chat. If delivery is uncertain, check Gmail’s Sent folder before trying again.

Calendar access is read-only. Each account needs its own Google Calendar connection. Mail and calendar results appear in WhatsApp and stay out of CrabGPT’s searchable transcript. Natural-language requests go to the model to decide what you’re asking. Use the commands above to skip that step. See [Google account setup](LINUX.md#google-accounts).

### Coding with Codex

Send `/sessions` and select a result with `/use 2`, or start work in an existing project folder with `/new project-name`. While connected, your ordinary messages, voice transcripts and photos go to that coding session. **Codex may run commands and edit files** within its permissions.

Check progress with `/status`, read recent turns with `/history`, or interrupt the task with `/stop`. Send `/chat` to return to ordinary chat. Leaving a session lets active work continue. Review approval requests on the host using `Review.command`. Full Access can change files outside the project and use the network. Only confirm a task you initiated and understand.

## Privacy and availability

- CrabGPT is an unofficial linked device. [WhatsApp may restrict automated accounts](https://faq.whatsapp.com/5957850900902049). Keep the linking QR code private. Revoke access from WhatsApp’s **Linked devices** screen.
- The host transcribes voice notes locally and keeps the audio in memory only. Regular audio attachments are saved as files. With history enabled, voice transcripts are searchable like typed messages.
- Relevant messages, transcripts, photos, document excerpts and prior context go to OpenAI using the linked account’s allowance. Public searches may share queries with search providers. Use public links without private information.
- Tell participants when history is enabled. The host account can read saved conversations and files. CrabGPT starts with new messages and does not import your old WhatsApp chats.
- For shorter, text-first replies, the linked owner can send “Airplane mode for 90 minutes” or “Airplane mode off” as a new message. This affects all connected chats. The host still needs internet access.

## Applying a local update

On the host, review the changes and run `./Stage.command`. In Message yourself or a one-person group, send “Check bridge update” and then “Apply bridge update” as separate new messages. After reconnecting, send “Bridge health”. See [Linux setup](LINUX.md) for service management and troubleshooting.

## License

[MIT](LICENSE). The optional whisper.cpp component has its [own license](voice/LICENSE).


## AI Use

Obviously created by coding agents. Enjoy this slop at its finest.
