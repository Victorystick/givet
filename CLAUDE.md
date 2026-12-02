# givet

## Design discipline

- Before proposing new API, name the smallest change that could work, often
  relaxing or extending an existing rule, and say concretely why it falls
  short. If it doesn't fall short, propose that instead.
- Every new exported identifier needs a caller in this repository: an
  example, a test of real behaviour, or petclinic. No API for hypothetical
  users.
- Prefer designs that fail safe: forgetting something should cost
  performance, not correctness.
- Instrumentation (spans, metrics, attributes) answers a stated question.
  Don't add it because a hook makes it easy.
- When exploring, build the minimum that tests the idea and list possible
  extensions in the PR description rather than implementing them.
- Before opening a PR, list what could be cut and cut it.
- Breaking changes are allowed before v1.0, but they aren't free: a change to
  givet's API forces a release before otelgivet can follow.
