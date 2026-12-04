# End-of-Turn Git Commit Rule

When you finish implementing and verifying changes inside any Git repository, commit all non-ignored files you created or modified in your task before ending your turn (`git -C <repo> add <explicit-paths> && git -C <repo> commit -m "<concise summary>"` — never `git add -A` or `.`, and never stage secrets, `.env` files, or build artifacts). Skip committing only when the user explicitly asked not to commit, when pausing to wait for a running background task or subagent wakeup, or when asking a blocking clarification question before implementation is complete.
