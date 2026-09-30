# Task: Fuzzy path ranking

- **id:** t3
- **slice:** find
- **status:** proposed

## Acceptance criteria

- [ ] Ranking is a subsequence score with two alignments: earliest-end backward pack and latest-start forward pack. The higher score wins.
- [ ] A space splits AND terms. Terms are not concatenated.
- [ ] Case folding is ASCII in place and keeps the string length.
- [ ] Default limit is 50 and the cap is 200. An empty query returns the first `limit` paths in order.
- [ ] Parallel scoring starts at 4096 candidates or more. The hit allocation stays bounded.

## Interfaces this task owns

- `Fuzzy` — ranks paths for `find`. Symbol-name ranking waits for the symbols slice.

## Test plan

`go test ./...`

Cover the basename highlight, camelCase-over-delimiter score, `st git`, the bounded one-character query, and `İ` not panicking. Spec: [docs/design/03-fuzzy.md](../../docs/design/03-fuzzy.md).

## Notes

This is not edit distance. A query character absent from the target does not match.
