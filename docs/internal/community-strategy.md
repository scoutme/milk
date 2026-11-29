# Community strategy

> **Positioning:** the community for people building, experimenting with,
> and evolving AI coding harnesses and agentic development workflows.
> Milk is the entry point, not the boundary.

Don't position the community as **"Milk users."** A broader identity is
more durable: it gives people a reason to join before adopting Milk and
makes the community resilient as the product evolves.

Community building here is a developer-community strategy, not a
social-media presence. The goal is a place where developers share
workflows, integrations, experiments, agents, configurations, feedback,
and ideas around coding harnesses and agentic development. The first
objective is not a large membership count: it is the first **50–100
genuinely interested developers** and enough useful interaction that
newcomers have a reason to stay.

## What we already have

The strategy builds on assets the project already owns — content and
credibility most communities have to fabricate at launch:

- **v1.0.0 "Milky Way"** — the first stable release is the natural
  launch milestone: the Show HN candidate and announcement anchor.
- **A measurement culture with honest negative results** — 100+ ADRs and
  findings like "cache warming closed as a same-provider wash" or "the
  lean prompt measured *worse*; rebuilt and re-measured". Stories about
  killed features are the rarest, most credible content in this space.
- **The eval harness and its reports** — benchmarks with transparent
  methodology already in the text: judged-cell coverage, known-noise
  caveats, honest tie labels. "Comparisons with transparent methodology"
  is not an aspiration here; it is the report format.
- **Verified demos** — `demo/` (vhs tapes + showcase manifest with
  calibration and assertion verification) produce demo videos and GIFs
  cheaply, and the whimsy release names are brand personality for free.

## Channel stack

| Channel | Priority | Primary purpose |
|---|---|---|
| Discord | ★★★★★ | Community, support, showcases |
| GitHub Discussions | ★★★★★ | Searchable knowledge, Q&A |
| Reddit | ★★★★★ | Organic discovery, reach |
| X | ★★★★☆ | Awareness, demos, build-in-public |
| Hacker News | ★★★★☆ | Launches, technical credibility |
| Dev.to | ★★★☆☆ | Long-term content discovery |
| YouTube | ★★★☆☆ | Tutorials and demos |
| LinkedIn | ★★☆☆☆ | Professional reach, partnerships |

*Stars rate a channel's eventual value; the launch plan below is the
order of entry. The two are deliberately different.*

The ecosystem they form:

- **milkai.dev** — product, documentation, landing page
- **Discord** — community hub: users, conversations, showcases, support
- **GitHub Discussions** — technical knowledge, ideas, contributions
- **Reddit / HN / X+Bluesky / Dev.to / YouTube / LinkedIn** — discovery

### Discord — the community hub

Create a dedicated Milk community Discord server. Discord is the best
home for iterative conversations and relationships around the project.

Suggested server structure — keep it simple at launch; a small, active
community beats many empty channels:

- **START HERE**
  - `#welcome`
  - `#announcements`
  - `#rules-and-faq`
- **COMMUNITY**
  - `#general`
  - `#show-your-setup`
  - `#workflows-and-agents`
  - `#showcase`
- **DEVELOPMENT**
  - `#help-and-support`
  - `#ideas-and-feedback`
  - `#integrations`
  - `#contributors`
- **SOCIAL**
  - `#off-topic`

### GitHub Discussions — the technical brain

Enable GitHub Discussions in the Milk repository and use it for
conversations worth preserving. Suggested categories: **Q&A**, **Ideas**,
**Show and Tell**, **Announcements**, **Polls**.

**Principle:** Discord is where people talk; GitHub is where knowledge
accumulates. Discord conversations are ephemeral; Discussions are
searchable and stay next to the code. Q&A from Discord graduates into
Discussions; recurring Questions graduate into docs.

### Reddit — organic discovery

Post in communities where developers discuss AI-assisted development,
LLMs, workflows, tooling, and programming. Earn credibility by
contributing to discussions — Milk should be the natural outcome of the
story, not the entire story. Examples:

- How I structured my AI coding workflow
- Using different models for different parts of the coding loop
- Lessons from building my own coding harness
- Stop worrying and love the code generator
- The classic *On the criteria to be used in decomposing systems into
  modules* (Parnas, 1972) — still the best paper on harness/module
  boundaries

### X / Bluesky — build in public

X is the initial choice when targeting AI developers; Bluesky can be an
additional presence. Content ideas: short video demonstrations, new
features, interesting agent failures and how Milk handles them, workflow
experiments, architecture decisions, community contributions, and
comparisons/benchmarks with transparent methodology. Make content useful
even to someone who doesn't use Milk yet.

### Dev.to — technical content and discoverability

Longer technical articles that keep bringing traffic over time — not a
release-note channel; articles that teach something. Candidate series:

1. Why I built Milk
2. What is a coding harness?
3. Building a model-agnostic coding harness
4. Designing agent workflows
5. Milk vs. traditional AI coding assistants
6. Building your own workflow in Milk

### YouTube

Tutorials and demos once a sustainable cadence exists — the showcase
tapes are the raw material. Do not commit to video before the written
channels run themselves.

### LinkedIn

Professional reach, partnerships, enterprise audience. Lowest priority;
repost milestone content, don't create for it.

## Operating model

What keeps the community alive after launch — the part community
efforts usually skip:

- **Ownership:** one named owner. Community work is a treadmill; without
  a name attached it dies in month two.
- **Time budget:** a sustainable ~30 min/day, not all-evenings. The
  cadences below fit inside it.
- **Support loop (owned):** questions answered promptly on weekdays
  (target: within 24h); recurring questions become docs or Discussions
  within the week. This is a responsibility, not an aspiration.
- **Security redirect:** "security issues → SECURITY.md, never
  #general" appears in the welcome message from day one.
- **Signals and a revisit date** — review at month 3:
  - ≥10 external setup/workflow shares (month 1)
  - ≥1 community-written guide or doc contribution (month 3)
  - weekly active posters beyond the maintainers
  - support-loop target met most weeks
- **Scale-or-stop rule:** signals green → double down on the winning
  channel. Signals red at month 3 → stop seeding the long-tail channels
  and keep only Discussions + one social surface.

## Launch plan

### Phase 1 — Foundation

One deliberate decision, stated explicitly: **Discord-first** (chosen),
because setup/workflow-sharing culture lives in real-time conversation.
The fallback is **Discussions-first** (zero moderation load, knowledge
compounds earlier) if moderation capacity is doubtful — pick one, don't
run both as empty shells.

1. Open Discord with the lean channel structure.
2. Enable GitHub Discussions.
3. Establish Milk's presence on X.
4. Prepare a clear landing page on `milkai.dev` linking all community
   destinations.
5. Write a concise welcome message and community guidelines.

### Phase 2 — Seed useful activity

6. Publish a few practical workflow examples and demos (raw material:
   `demo/` tapes, eval runs, ADR write-ups).
7. Invite early users personally.
8. Encourage members to share setups, workflows, integrations, and
   experiments.
9. Answer questions promptly and turn recurring questions into
   documentation or GitHub Discussions.

### Phase 3 — Discovery

10. Publish a technically interesting Reddit post that contributes to a
    discussion.
11. Launch on Hacker News when there is a compelling demo or milestone —
    the v1.0 line is that milestone; burn the HN launch once.
12. Publish technical articles on Dev.to.
13. Share short demos and progress updates consistently.

## Hygiene

- **Name check:** survey the "milk" / `milkai.dev` collision landscape
  (other "milk" projects exist) before investing in brand assets; secure
  the obvious social handles in Phase 1 even if unused.
- **Security and conduct:** SECURITY.md and CODE_OF_CONDUCT.md are linked
  from every community surface from day one.

## Bottom line

If starting tomorrow:

1. Open **Discord** (lean structure).
2. Enable **GitHub Discussions**.
3. Establish **X** as the initial social presence.
4. Use **Reddit** for deliberate discovery.
5. Reserve **Hacker News** for the v1.0 / strong-milestone launch.

The first objective is the first **50–100 genuinely interested
developers** and enough useful interaction that newcomers have a reason
to stay.
