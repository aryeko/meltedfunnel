# Documentation

| I want to | Read |
|---|---|
| Understand the project in five minutes | [The README](../README.md), then the [results](results.md) |
| Learn how it scales, hands-on | [The lab](lab.md): replay each step on your machine |
| Run it for my app | [Running meltedfunnel](operations.md), the [browser SDK](sdk.md) and the [API](api.md) |
| Measure it properly | [Benchmarks](../bench/README.md) |
| Change the code | [CONTRIBUTING.md](../CONTRIBUTING.md) |

## The steps

Every step has a design, written before the first run, and a write-up with the results. The write-ups also
have the raw reports, the guesses made beforehand and the problems that remain.

| Step | Design | Write-up | Code |
|---|---|---|---|
| 0. One table | [System design](system-design.md) | [Results](step-0/README.md) | [`step-0`](https://github.com/aryeko/meltedfunnel/tree/step-0) |
| 1. Indexes | [Design](step-1/design.md) | [Results](step-1/README.md) | [`step-1`](https://github.com/aryeko/meltedfunnel/tree/step-1) |
| 2. Batching and deduplication | [Design](step-2/design.md) | [Results](step-2/README.md) | [`step-2`](https://github.com/aryeko/meltedfunnel/tree/step-2) |
| 3. Rollups and partitions | [Design](step-3/design.md) | [Results](step-3/README.md) | [`step-3`](https://github.com/aryeko/meltedfunnel/tree/step-3) |
| 4. ClickHouse | [Design](step-4/design.md) | [Results](step-4/README.md) | [`step-4`](https://github.com/aryeko/meltedfunnel/tree/step-4) |
| 5. Funnels, retention, identity | [Design](step-5/design.md) | [Results](step-5/README.md) | [`step-5`](https://github.com/aryeko/meltedfunnel/tree/step-5) |
| The dashboard | [Design](dashboard/design.md) | [Results](dashboard/README.md) | [`main`](https://github.com/aryeko/meltedfunnel) |

The predictions in the write-ups are by Arye, who builds meltedfunnel, and by Claude, the AI model that
they design and build it with.

[Product requirements](prd.md) say what is being built, for whom, and what counts as done.
