---
name: query
description: Answer a question from KB evidence without changing knowledge
argument-hint: "<question>"
---

If the user supplied no question, ask for it. Use the registered `kb` skill
and the requested source. For a known local
page or literal, use native Grep/Read first when policy permits unlogged direct
access and the host enforces the authorized curated scope, including symlinks.
Otherwise use `kb get <page>` or `kb recall "literal"`. For headings and related
pages, use `kb map "topic"` then `kb get-node <id>`. For a remote query, use
the authorized project client. Cite the supporting passage and leave knowledge unchanged.
