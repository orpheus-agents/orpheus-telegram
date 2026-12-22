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

## Development workflow

* Write comprehensive tests alongside each implementation.
* Once the Makefile provides the targets, run `make fix gofix check` after implementing changes.

## Documentation

* Write in English.
* Follow Maxim Ilyakhov's "Write, Cut" principles. Be concise without losing substance.
* Prefer clear structure, diagrams, and lists over long blocks of text.
* Keep the README short. Document individual features in `docs/`.
