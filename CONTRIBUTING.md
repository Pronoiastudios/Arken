# Contributing to Arken

I want people with quite different ways of working to be able to use Arken.
That includes being able to change their minds halfway through a conversation.
A contribution should leave that choice with the person using it. I apply the
same rule to my own preferred way of working.

## What belongs here

Read [AGENTS.md](AGENTS.md) first. It contains the working agreement, hard
boundaries, and invariants that contributions must preserve.
[docs/DESIGN.md](docs/DESIGN.md) explains the relevant behavior in more detail.

### Arken’s core

- One Go application, one provider path through OpenRouter, direct tools, and
  local SearXNG for search.
- A terminal conversation with durable, append-only sessions, branching, and
  compaction that preserves the original conversation.
- User control over actions, permissions, protected paths, and spending.
- Faithful model requests, tool results, reasoning replay, and reported usage.
- A focused interface that keeps conversation state clear and responsive.

### Proposing changes

I welcome bug reports and fixes, documentation corrections and performance
improvements that preserve Arken’s design. In particular, if you find a problem
with the terminal interface, please include the terminal size and the steps
that led to it.

I’d like to keep the design of the TUI in my hands. Fixing a dialog that clips
its contents on resize fits here. Changing the layout or the way people
navigate the conversation is a design proposal. Please discuss those ideas
and any new features with me before you start implementing them.

For changes to [what Arken says to the model](AGENTS.md#what-arken-says-to-the-model),
consider two people who press `Tab` to enter Discuss. One wants to draw up a
plan. The other wants to find out whether the project is worth pursuing at
all. A prompt that tells the model to start planning has made that choice
for both of them.

Subagents, a multi-agent framework, MCP, a plugin system, additional provider
paths, and a separate summarizer model are outside the upstream design. These
are deliberate boundaries. Forks are welcome to explore those ideas.

## Preparing a PR

Keep a PR focused on one problem. Explain what changes for the user, why the
change belongs in Arken, and how you verified it. For a bug fix, describe the
failure and how to reproduce it. For an interface change, show the result and
state whether it was visually reviewed.

Follow the verification guidance in [AGENTS.md](AGENTS.md). Use isolated,
synthetic data and fake providers. Do not use real conversations, credentials,
or protected personal paths as fixtures, or spend money on verification without
explicit authorization. State which checks ran and any limits of that evidence.
Documentation-only changes need a wording and link check; they do not need an
application rebuild.

Add a test when it catches a specific wrong change worth preventing. Explain
what failure it guards against. Keep the relevant design documents current when
an accepted change alters behavior.

## Contribution terms

By submitting original work for inclusion in Arken, you offer it under the GNU
Affero General Public License, version 3 only (`AGPL-3.0-only`), as provided in
[LICENSE](LICENSE). You retain copyright in your contribution; no copyright
assignment is required.

Only submit work you have the right to contribute. Preserve third-party
copyright notices and licences. Changes to separately licensed third-party
files must respect their existing licence terms. If you add or change a
dependency, update [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and identify
its licence.

## Taking a different direction

If you want a harness built around a particular way of working, I hope
Arken makes a useful starting point. Fork it and make it your own. Subject
to the [software licence](LICENSE), you can change the design and these
contribution rules. You don’t need my approval or have to offer your
changes back to Arken.

If you distribute that fork as an independent application, use a distinct
application name and clearly identify it as independent. Identify its maintainer
and direct bug reports and support requests to your own project, so users know
who released and supports their version. You may say it is "based on Arken."
Preserve the required licence and copyright notices and
follow [NAMING.md](NAMING.md). A development fork used to prepare a PR does not
need to rename the application.
