# Articles

Measurements and design notes from building [milk](https://milkai.dev/). Each article reports what
we measured on the current release, with the per-run data
[published file by file](https://milkai.dev/eval-data/).

- **[One long session, two harnesses: milk costs 1.2× pi, and remembers](one-long-session-two-harnesses.md)** —
  a twelve-turn engagement over two sessions against pi on the same model:
  what memory across sessions buys, what it costs, and why rebuilt history
  breaks prefix caches.
- **[On a 4B model, whatever opens the message is the task](small-model-reads-the-first-thing.md)** —
  a few lines of context in front of a request made a small model ignore it;
  the same lines after it changed nothing.
- **[Keeping a prompt cache warm: when it pays and when it doesn't](keeping-a-prompt-cache-warm.md)** —
  a cost model for idle gaps, measured on a 5-minute-cache provider and on one
  whose cache outlives half an hour.
- **[Tool search for endpoints that don't have it: a client-side design](client-side-tool-search.md)** —
  deferred tool loading for chat-completions-style endpoints without breaking
  the prompt cache or letting a guessed call do damage.
