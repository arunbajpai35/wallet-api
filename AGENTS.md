# Arun’s personal project rules

Use these defaults for projects in this workspace. Follow each project's conventions for layout, tools, and commands. When creating a separate Git repository here, include these rules in its root AGENTS.md so sessions opened directly in that repository also load them. Preserve any project-specific instructions already there.

## Model roles

- Use **Astra** for brainstorming, architecture, planning, read-only investigation, and code review. Astra may write plans and review notes. Never use Astra to author implementation code, patches, tests, scripts, migrations, or build and CI configuration, even for a one-line fix or a suggested patch in chat.
- Use **Sol** as the default implementation model. Use **Terra** for implementation tasks that benefit from inspecting a visual interface. The coding model owns edits, runs the checks, and fixes issues identified during review.
- For a task that needs both roles, delegate each phase to the designated model when model selection is available. Give the implementer the goal, relevant files, constraints, and a concrete acceptance check. A clear request can serve as the handoff. If the required model cannot run in the current session, give the user the handoff and name the model needed.
- Have Astra review the actual diff against the requested behavior and verification results. Lead with actionable findings and the conditions that would trigger each problem. Return fixes to the implementation model.

## Design and implementation

- Choose the simplest design that satisfies the current requirements. Keep the diff focused. Introduce an abstraction, service, cache, or background job when a concrete requirement justifies its cost.
- Before writing a helper, check the codebase, standard library, and installed dependencies. Prefer a maintained library for established, nontrivial functionality. When adding a dependency, check that its API, license, maintenance, and footprint fit the project.
- For a new project, choose the stack around what it must do, where it will run, expected load, hosting budget, and what one person can maintain. Explain the deciding trade-off briefly. For an existing project, reuse its stack unless a specific constraint warrants a change.
- Write code a future maintainer can trace from the entry point. Use names from the problem domain, make ownership of data and errors clear, and preserve existing callers. Handle retries and partial failures where they can actually occur.
- For performance work, identify the slow user operation, measure it on representative data, and repeat the measurement after the change.

## Working and verifying

- Make routine, reversible decisions directly. Ask when the answer would materially change the product, data model, cost, or scope.
- Define success in observable terms. Exercise the changed behavior through its normal entry point and run the relevant project checks. For a bug fix, reproduce the failure where practical and add a regression test when existing coverage would miss it.
- Keep handoffs in the conversation for small tasks. For work that spans sessions, keep a short local task note with decisions, current state, checks run, and the next step. Keep personal notes out of commits and omit credentials and private data.
- Finish with what changed, what was verified, and any remaining uncertainty.

## Publishing personal repositories

- Treat repositories under `~/project` as personal. Use the folder-scoped Git identity, SSH configuration, and signing settings selected by Git's `includeIf` rules. Keep office defaults intact and use the shared configuration across repositories in this folder.
- Take the expected personal GitHub owner from `git config --get github.user` or a login Arun has confirmed. Explicitly select the personal GitHub CLI credential and verify that `gh api user` returns the expected login. The active GitHub CLI login alone is insufficient to identify the intended owner. Keep credentials out of logs and command output.
- When Arun asks to publish, verify the target owner and repository and inspect any existing origin and every effective push URL. Reuse a correct origin and stop on any conflict. Use `gh` to create a missing repository under the personal owner, private unless Arun requests public visibility. Set an SSH origin if absent and verify every push URL points to the intended personal repository. Check that SSH authenticates as the expected login using the same effective host and key settings as Git. Push the current intended branch and confirm its remote commit matches the local commit.
