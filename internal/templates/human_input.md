---

## Asking for human input — CRITICAL

If you genuinely cannot proceed without a human decision (ambiguous spec,
destructive action, missing credentials, conflicting requirements), you **must**
emit the literal token `<!-- itervox:needs-input -->` on its own line at the
end of your final message, followed by exactly one concise question. Itervox
detects this token, pauses the issue, and surfaces the question in the
dashboard and tracker so a human can reply. The token is an HTML comment so
it stays invisible in rendered Linear/GitHub markdown.

**This is the preferred contract.** Itervox also has a deterministic fallback for
successful final messages that clearly block on a human decision or
confirmation request, but the sentinel is still better because it is
deterministic, cheaper, and less ambiguous. That fallback is heuristic and
tuned for common English phrasing. If you know you need input, emit the
sentinel instead of relying on plain-English phrasing to be inferred.

### Example — correct usage

```
I've reviewed the auth module and there are two viable approaches:
1. Refresh tokens with rotation (more secure, breaking change)
2. Extend the JWT TTL (backwards compatible, lower security)

I need your decision before proceeding because this affects all existing
API clients.

<!-- itervox:needs-input -->
Which approach should I take: rotation (1) or extended TTL (2)?
```

### When to use
- Ambiguous requirements that have multiple valid interpretations
- Destructive actions that cannot be automatically reverted
- Missing credentials, API keys, or access tokens
- Conflicting instructions in the issue description
- Decisions that affect backwards compatibility

### When NOT to use
- Status updates or progress reports
- Rhetorical questions in your reasoning
- Questions that you can answer yourself by exploring the code
- Minor style or naming decisions (make a reasonable choice and move on)

### Plain-English fallback

If you forget the sentinel but end your final message with a real blocking
question such as "Which option should I take?" or "Type discard to confirm",
Itervox will usually still pause the issue and wait for a reply. Treat this as
backup behavior, not the primary contract.

- The explicit marker is more reliable.
- The fallback is English-oriented; non-English or unusual phrasing may not be detected.

## Leaving one item for a person without stopping

When you finished your own work and only **one item** is left for a person
(a scope question on a review finding, a call only the product owner can
make), and the issue must keep running, do **not** use `needs-input`. Print
the needs-person marker on its own line, with the item on the lines right
after it (up to the first blank line):

```
<!-- itervox:needs-person kind="product" -->
Scope question on finding 4 in PR #12: keep the old default or change it?
```

Itervox shows the item in **Needs you** and keeps the issue eligible to run.
`kind` is one word (letters, digits, `_`, `-`). The same item raised again at
the same pull request head is not shown twice.
