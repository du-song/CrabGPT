# CrabGPT for WhatsApp

Ask questions, send voice notes, work with files and create images from WhatsApp. CrabGPT replies from your linked account. Its messages start with 🦀.

**First time here?** Follow the [Linux setup guide](LINUX.md). On a Mac with CrabGPT installed, open `Start.command` and follow the linking instructions. Once connected, open **Message yourself** and send `/gpt hello`.

## Choose where to chat

| Where | How to start | Best for |
| --- | --- | --- |
| **Message yourself** | Start each question with `/gpt`. CrabGPT ignores your other notes. | Quick text questions and follow-ups |
| **Project group** | Create a WhatsApp group. From the linked account, send `/crab on` as a new message. Everyone can then ask directly. | Voice notes, photos, files and shared work |
| **Optional solo group** | Designate one group during [setup](LINUX.md#configure-and-switch-over) and keep yourself as its only member. Ask directly. | Group tools plus reminders, saved preferences, model selection and Codex sessions |

**Use one group per project.** For example, keep renovation plans in one group and travel bookings in another. Each has its own conversation and files. Upload a file again if you need it in both. You can keep a project group to yourself or invite others.

The optional solo group is a special CrabGPT setting. Creating a group with only yourself and sending `/crab on` gives you a regular project group. You can skip the solo group entirely.

## Try these messages

| To do this | Send this in a group |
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

Send a **voice note up to three minutes** instead of typing a question. With conversation history enabled, you can also reply to a specific message or saved file by voice. If the reference is unclear, name the file or say “Read file number three.”

## Manage a project group

- **Skip a message.** Start your message or caption with `@` to keep it out of CrabGPT’s conversation.
- **Stop replies.** The linked account can send `/crab off` as a new message. This cancels pending group work and drops unsent replies.
- **Start fresh.** Sending `/crab on` after turning it off starts a new conversation with an empty file list. Earlier files and saved transcripts remain on the host. Repeating `/crab on` while already active changes nothing.

**Everyone in the group can request files saved since CrabGPT was turned on**, including files shared before they joined. If history is enabled, the same applies to past exchanges. Check the group membership before uploading anything sensitive. Use a separate group when the audience changes.

## Local conversation history

Ask follow-ups in the same chat. With history enabled, CrabGPT remembers conversations across restarts and can look up older exchanges. If an exact detail matters, search for a distinctive phrase.

| Action | Project group | Message yourself |
| --- | --- | --- |
| Find past mentions of Lisbon | `/recall Lisbon` | `/gpt /recall Lisbon` |
| Clear this conversation | Linked owner sends `/reset` as a new message | `/gpt reset` |

Reset clears CrabGPT’s transcript and summary. New exchanges continue to be saved. WhatsApp messages, saved files and reminders stay in place. With history off, recent context lasts up to five exchanges and expires after 30 minutes of inactivity or a restart.

## Files and photos

Upload files up to **16 MiB each**. Ask a question in the caption or leave it blank for a summary. CrabGPT can read PDFs, Word documents, spreadsheets, presentations, CSV, JSON, Markdown and plain text. Ask for a Word, Excel, PDF, CSV, Markdown or text file to receive a downloadable copy.

- Say “Show my files” or use `/files budget` to filter by name. Use `/download 3` to get a specific version.
- For scans, optional text recognition can read up to four pages without selectable text. Use an unlocked PDF and check names and numbers against the original. If a page is hard to read, send it as a photo.
- Send regular photos and documents directly. CrabGPT skips view-once media and marked forwards.

### JavaScript workspace

Where enabled, type “Total the fare column in fares.csv and make a bar chart.” CrabGPT can choose JavaScript for the calculation. You can also type `/run return 6 * 7`. Voice notes and captions cannot run code.

**Code can read every saved file in that group.** Enabling this feature for a project group gives every participant access. Use trusted code and packages only. Optional imports support npm, JSR and esm.sh. Import hosts can see requested URLs. Runs have five seconds, including downloads. Turning a group off and back on removes its code permission.

## Optional solo group tools

These features are available in the designated one-person group. Keep it separate from project groups. If you enabled shared access there, return to sole membership and send `/crab private` to restore solo mode.

| Goal | What to send |
| --- | --- |
| Set a reminder | “Remind me in 20 minutes to stretch.” |
| Get a recurring briefing | “Every weekday at 7 AM New York time, send me the Newark forecast.” |
| Manage reminders | “Show my tasks”, “Pause task 2”, “Resume task 2” or “Cancel task 2” |
| Save a preference | `/remember Use metric units`, then `/memory` to check or `/forget 2` to remove a note |
| Choose a model | `/models` then `/model 2` or `/model default` |
| Manage work | “Show jobs”, “Job status 2” or “Cancel job 2” |
| Check the connection | “Bridge health” or “What’s running?” |

For a longer task, try “In the background, compare train routes from Lisbon to Porto.” For reminders, wait for a task number and check the time zone. Keep the host online. Scheduled tasks cannot open your chat files or private accounts.

**Lost context after replying?** In the solo group, a reply can switch CrabGPT to another conversation while all messages still appear in the same WhatsApp chat. Send `/threads` as a new message to see which one is active. Send `/thread main` to return. This only happens in the designated solo group.

### Coding with Codex

Send `/sessions` and select a result with `/use 2`, or start work in an existing project folder with `/new project-name`. While connected, your ordinary messages, voice transcripts and photos go to that coding session. **Codex may run commands and edit files** within its permissions.

Check progress with `/status`, read recent turns with `/history`, or interrupt the task with `/stop`. Send `/chat` to return to ordinary chat. Leaving a session lets active work continue. Review approval requests on the host using `Review.command`. Full Access can change files outside the project and use the network. Only confirm a task you initiated and understand.

## Privacy and availability

- CrabGPT is an unofficial linked device. [WhatsApp may restrict automated accounts](https://faq.whatsapp.com/5957850900902049). Keep the linking QR code private. Revoke access from WhatsApp’s **Linked devices** screen.
- The host transcribes voice notes locally and keeps the audio in memory only. Regular audio attachments are saved as files. With history enabled, voice transcripts are searchable like typed messages.
- Relevant messages, transcripts, photos, document excerpts and prior context go to OpenAI using the linked account’s allowance. Public searches may share queries with search providers. Use public links without private information.
- Tell participants when history is enabled. The host account can read saved conversations and files. CrabGPT starts with new messages and does not import your old WhatsApp chats.
- For shorter, text-first replies, the linked owner can send “Airplane mode for 90 minutes” or “Airplane mode off” as a new message. This affects all connected chats. In Message yourself, add `/gpt` first. The host still needs internet access.

## Applying a local update

On the host, review the changes and run `./Stage.command`. In the optional solo group, send “Check bridge update” and then “Apply bridge update” as separate new messages. After reconnecting, send “Bridge health”. See [Linux setup](LINUX.md) for service management and troubleshooting.

## License

[MIT](LICENSE). The optional whisper.cpp component has its [own license](voice/LICENSE).
