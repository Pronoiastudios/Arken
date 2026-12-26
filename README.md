# Arken

[Installation and user guide](docs/USAGE.md#build-on-linux) · [Contributing](#contributing) · [AGPL-3.0-only](docs/USAGE.md#licence)

Arken is a terminal agent harness for Linux written in Go, with direct tools, durable sessions and a local search backend. It has a single provider integration through OpenRouter and a deliberately small core. Arken started because I felt that the harnesses I used were often getting in the way of what I wanted to use my agent for, by providing instructions about behaviour and methodologies that fought me for the model's attention.

![Arken’s entry screen with New selected beside Resume and Quit](docs/screenshots/entry.png)

Eventually, this gave Arken its conceptual basis. Simply put, Arken does not claim to have any idea what tasks you want to use an agent for, and makes few assumptions about how you want a model to behave or how you want it to communicate with you. Arken is a harness that tries its best to shut up. It says very little, and what little it says it tries not to repeat, while still trying to provide a proper environment for an agent to operate in. This was a surprisingly difficult thing to do. Language—the thing AI generates and understands, the territory the user shares with their agent—is something of a tricky thing. [Here's what Arken says to the model and how often it says it.](docs/INSTRUCTIONS.md)

What resulted from this was a harness that, for better or worse, is as efficient as the agent you pick, or thereabouts. Arken makes no claims about improving a model's behaviour, nor is it particularly interested in doing so. What it can safely claim is that it affords you a more naked relationship with the model, leaving you considerably more responsible for establishing what you want from it.

What Arken does know is that models like GLM-5.3-flash and DeepSeek V4 are pretty competent, and that newer models, developed with the same care, are likely to be even better, while recent frontier models are better still.

As models improve, telling them what you want is increasingly more useful than having the harness tell them how to go about it.

Use your prompts to align the model with the task you want it to perform. Press `Tab` for Discuss mode if you want the relative safety of disabling tools that can modify files or execute commands (particularly useful with models whose eagerness to code would have them generate seven Python scripts in response to a "hi"). Alternatively, you can have Arken append a text file containing instructions (your global `AGENTS.md`, for example) to its system message. Those instructions become part of what the harness itself says to the model. See [how to add or swap instruction files](docs/USAGE.md#additional-instructions), [Discuss mode](docs/USAGE.md#discuss-mode) and [tool permissions](docs/USAGE.md#permissions).

![A conversation in Discuss mode about whether Mara misses her train on purpose, with reads of three chapters and a timetable](docs/screenshots/transcript.png)

*The conversation and tool calls in these screenshots were written for the example.*

The lack of features Arken sports is either due to the considerations above or because I never used them, never felt the need to try them, or never managed to convince myself that they needed to be part of a harness. [A few ramblings on what I left out.](docs/RAMBLINGS.md)

Overall, these design decisions make Arken a fairly opinionated program, based pretty much solely on my opinions on these subjects. This makes Arken something that, by its nature, isn't for everyone. Hopefully, people other than me will find a use for it. Codex is still my default harness; however, I've been driving Arken pretty much daily this past month, testing it, tuning it up and fixing whatever mistakes I find. As far as the TUI goes, it is the focused and pleasant environment I wanted.

I'm not a programmer. Arken was 100% vibed into existence, and I'm not, nor have I any pretensions to be, a developer. Take this as you may.

## A few things Arken does

**Branching.** Press `Ctrl+B` to go back to an earlier point in the conversation and pursue the digression. If anything came of it, press `s` in the branch picker before jumping back to the original branch. Arken will bring along a summary of what you found. Both branches remain available. Your files, however, are in whatever state you left them in. Only the conversation branches.

![The branch picker with “Did she actually pick it up?” selected and the summary option on](docs/screenshots/branch-picker.png)

**Compaction.** When the conversation gets too long, Arken asks the current model to [summarise the older exchanges](docs/INSTRUCTIONS.md#what-happens-during-compaction) and keeps the recent ones verbatim. The originals stay on disk. You can still go back and branch from a message the model can no longer see.

**Getting a word in.** If the model is halfway through a job when you realise you’ve sent it off in the wrong direction, you can [queue a message](docs/USAGE.md#queued-messages) and press `Ctrl+Enter` to have it delivered after the next batch of tool calls. Otherwise it waits for the model to finish its turn. You can edit queued messages with `:queue`.

**Looking things up.** With SearXNG configured, the model can search the web. With your permission it can fetch pages and extract text from PDFs it finds. If the model supports images, you can also attach a screenshot of the passage you’re arguing about. All of this works in Discuss mode.

## A word about prompt caching

I have a vested interest in keeping the cost of operating an agent reasonably low, as I’m the one paying for it.

If we’ve been talking for an hour, I’d quite like the provider to reuse the work it’s already done on the first fifty-nine minutes. Arken takes considerable care to keep the beginning of successive requests identical and sends OpenRouter the same session ID throughout the conversation. Even switching in and out of Discuss leaves the tool descriptions alone. Arken announces the change further down the conversation and enforces the restrictions itself.

Arken relies on [implicit prompt caching through OpenRouter](https://openrouter.ai/docs/guides/best-practices/prompt-caching). Supported OpenAI models, Google’s Gemini models from 2.5 onwards and models served by DeepSeek and Z.AI can all reuse earlier input automatically. Actual reuse depends on the model, provider and length of the prompt. Type `:tokens` to see what the provider reported.

**Arken makes no provision for prompt caching with Anthropic’s Claude models.** Even [Claude’s automatic caching on OpenRouter](https://openrouter.ai/docs/guides/best-practices/prompt-caching#anthropic-claude) requires an explicit request to enable it. Arken doesn’t send `cache_control`. I couldn’t afford to test Claude. If you use it with Arken, assume you’ll be paying for the full input on every request.

## Future

Arken started by questioning the identity of the harness itself in the current fast-moving times. As AI technology improves, and agents increase in efficiency, the infrastructure the harness needs to provide an agent will certainly change. Arken tried to provide the bare minimum an agent needs and no more. Future development will likely be in the direction of making it better for the user, AI agents are pretty good at taking care of themselves.

## Contributing

Arken is designed to keep things neutral. It cannot accommodate case-specific workflows, my own included, no matter how interesting or smart they are.

I’m quite happy with the scope of Arken. Bug reports, fixes, corrections to the documentation and performance improvements are welcome. Please keep contributions within that scope and read `AGENTS.md` before you start. You’ll find it alongside the [contribution and naming guidelines](docs/USAGE.md#further-reading).

If you’ve read this far thinking you’d have done half of it differently, I’m hoping that Arken’s reluctance to prescribe how you work makes it a good starting point for the harness you have in mind. Fork it and make it your own. If you release it as an independent application, give it a name of its own as well.

## Acknowledgements

I made Arken mostly using [Codex](https://github.com/openai/codex). 

Inspiration from other harnesses as harnesses, besides the aforementioned Codex, came by standing on the shoulders of [Crush](https://github.com/charmbracelet/crush), [OpenCode](https://opencode.ai/), [Pi](https://pi.dev/) and [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness).

My thanks to the people who made all five.
