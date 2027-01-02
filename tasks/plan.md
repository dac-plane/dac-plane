# Let a submitter declare third-party content in a brief

Tracker: [#243](https://github.com/dac-plane/dac-plane/issues/243), follow-up 4 of
[ADR-0036](../docs/adr/0036-decide-connector-calls-on-attempt-exposure.md), which decides the behaviour. No schema
migration: `attempt_exposure` already accepts an observed brief.

1. Contract: optional `external_content` on `SubmitTaskRequest`, and a brief among the observed exposure reasons. Verify
   the schemas against the Go types.
2. Submission: append an observed `brief` entry beside the unknown one, so a rule on the brief's unknown authorship still
   matches. The field is part of the idempotency digest only when set, so earlier submissions still replay. Verify both.
3. New attempts for the same brief keep the declaration: a migration carries it, and rework copies it. Verify rework after
   a migration.
4. Before schema 26, refuse a declaration instead of losing it. Verify that other submissions are accepted.
5. A2A: `metadata.dacPlaneExternalContent` on a new task, refused on a reply. Verify both.
6. User guide and the v0.9.0 release note.

Out of scope: trusted sources (#244), and declarations about answers or review feedback.
