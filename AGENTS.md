# AGENTS.md

Read [README.md](README.md).

## Environment

* Go 1.27

## General rules

* Do not preserve backward compatibility.
* Choose the simplest implementation that fully meets the current requirements.
* Prefer established, well-maintained libraries over custom implementations.
* Fix the root cause of each problem.
* Suggest best practices even when they require refactoring.

## Localization

* Route every user-facing Telegram message written by the connector through
  the localization system, including command replies, help, notices, and errors.
* Use the configured language. Keep complete message templates in the translation
  catalogs and add each new message in every supported language.
* Preserve the language of user messages, agent commentary, and agent answers.

## Development workflow

* Compare shared Orpheus behavior with the
  [Mattermost connector](https://github.com/orpheus-agents/orpheus-mattermost)
  and its tests. Check edge cases and cover intentional differences in tests.
* Write comprehensive tests alongside each implementation.
* Define what each metric measures in its help and in `docs/PROCESS.md`.
  Document gauge sampling and freshness. Test exported samples for success,
  local rejection, retries and cancellation when applicable.
* Pull requests:
  * Request a review from `@OrpheusReview` on every PR.
  * Merge only after CI passes and `@OrpheusReview` finishes reviewing the latest commit, subject to the round 7 exception below.
* PR reviews:
  * Wait for the review to finish before pushing changes. Pushing changes mid-review cancels it and requires a new review request.
  * Evaluate each comment and push fixes for constructive feedback. Reply to every comment and resolve each thread.
  * If the reviewer raised issues in rounds 1–6, request another review after pushing fixes and resolving all threads. After round 7, push any final fixes and wait for CI to pass. The seventh review satisfies the review requirement for those fixes.
  * Aim for a review with no findings within 7 rounds per PR.

## Documentation

* Write in English.
* Follow Maxim Ilyakhov's "Write, Cut" principles. Be concise without losing substance.
* Prefer clear structure, diagrams, and lists over long blocks of text.
* Keep the README short. Document individual features in `docs/`.
