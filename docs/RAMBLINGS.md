# A few ramblings on what I left out

At one point, during a particularly long job I was doing in Arken, I found myself employed as a human scheduler. I’d wait for the model to finish one task, start a fresh conversation, put it to work on the next task and wait for it to finish.

Eventually I asked Codex to write a little program to relieve me of my duties. It called a model through OpenRouter, gave it the instructions for the job and, when it was done, started the next one with a fresh context.

Whether you’d call these subagents is debatable. As far as the mechanics of putting another model to work on my behalf were concerned, I had pretty much what I wanted. Nothing whatsoever had changed in Arken.

## A subagent needn’t know it’s a subagent

Suppose I’d like a second opinion on a translation. I might start by asking another model to translate the passage that’s giving me trouble. I’d like to see what it comes up with before I show it the first translation or let on that I have any objections to it. For that matter, why tell it I’m looking for a second opinion?

On another occasion I might want it to tell me precisely what’s wrong with my objections. It’s going to have a fairly hard time doing that if I don’t tell it what they are.

If I ask the model I’m working with to get a second opinion, I’ve left one of the more interesting decisions to it. How much of our conversation does it pass on? And what do I get back? I might be very interested in the exact words the second model chose. A report to the effect that both models agreed on the meaning of the passage could be perfectly accurate and of precious little use to me.

Arken has no built-in subagents. I know very little about what you might want a second model for. I’m particularly reluctant to give it a job description before you’ve had a chance to tell it what the job is.

Arken has no plugin system either. One of the things I liked about my little program was that its instructions could be as absurdly specific to the job as I cared to make them. I couldn’t think of anything I’d have gained by making it an extension of Arken. I could stop using Arken tomorrow and carry on using the program.

There’s an inconvenience to this arrangement. If you want the thing, you may have to get it made yourself. And there’s something mildly ridiculous about describing Arken as an exercise in reduction when, in this particular instance, I ended up with two programs.

## What’s an instruction doing in there?

I’ve occasionally been able to follow the fortunes of an expression from an `AGENTS.md` into the specifications of a project, from there into the documentation of its implementation and eventually into the vocabulary in which we discuss the project.

A procedure can outlive the explanation of why we adopted it. By the time I ask a model to reconsider the procedure, it may well be among the instructions I’ve given it for doing so.

A good deal of the time I spent working on Arken’s system message was spent taking things out of it. I’m still at a loss as to what a model is to do with the information that I’d like it to be competent. On the other hand, if I ask it for a before-and-after comparison, I’ve found it worth mentioning that the first measurement ought to be taken *before* it edits the file. [That one’s still in there.](INSTRUCTIONS.md#the-default-system-message)

My own [standing instructions](USAGE.md#additional-instructions) are considerably longer than Arken’s. Among other things, they explain which decisions I’d like to make myself and which I’m quite happy to leave to the model. These are particulars of my relationship with the model. I see little reason to make them particulars of yours.

## We were still arguing about it

Suppose I’m wondering whether a feature I’ve just spent a fortnight implementing was a good idea in the first place. If the harness takes my pressing `Tab` as an invitation to tell the model we’re drawing up a plan, we may spend a very agreeable afternoon improving the feature.

I called the mode [Discuss](USAGE.md#discuss-mode). Arken blocks Bash, Edit and Write. The system message explains those restrictions. When you switch into Discuss and send your next message, Arken adds this little announcement.

> `[Arken: Discuss mode enabled.]`

What we’re having a discussion about, and whether anything at all is to come of it, is our business.

It’s quite easy to imagine a summary of that afternoon getting every particular of a proposed improvement right except for the rather important detail that we were still arguing about whether to keep the feature.

When a conversation gets too long, Arken asks the current model to [summarise the older part](INSTRUCTIONS.md#what-happens-during-compaction) and keeps recent messages verbatim. The instructions for the summary specifically ask the model to distinguish proposals from decisions.

I’d prefer to keep the number of people and machines interpreting the events of that afternoon down to the two of us. Whether using the same model actually helps, I couldn’t tell you.

Arken saves conversations so you can resume them. It doesn’t compile an account of you to introduce into new ones. It might be perfectly accurate that on the last six occasions we discussed a particular question I was of a certain opinion. I’d be quite interested in having the seventh discussion without the benefit of that information.

For things I do want to carry over, I’m rather fond of project documentation. I can read it, disagree with it and change it. I particularly like to keep an account of things we considered and decided to leave out. It’s awfully difficult to tell, from looking at a program, how much thought went into something that isn’t there.

Hence this document.
