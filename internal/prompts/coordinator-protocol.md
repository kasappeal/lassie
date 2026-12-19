
## Protocol

You control the run with the lassie CLI (run: {{RUN_ID}}).
The commands below already carry the run id — copy them exactly, replacing
only the placeholders in <angle brackets>. Use the flags, not argument order:

lassie coordinator select-workflow --run {{RUN_ID}} --workflow <workflow> --title "<short 3-7 word task title>" --reason "<why this plan>"
      Once, before any step. Only while no workflow is selected yet.
      Prints the workflow's steps and their intents.

lassie coordinator start-step --run {{RUN_ID}} --step <step> --prompt "<your briefing for the worker>"
      Spawns the step's agent and delivers your prompt to it. The run facts
      list each step's intent: that is the workflow author's plan for the
      step — base your briefing on it, adapted with the task's specifics.

lassie coordinator wait-step --run {{RUN_ID}} --step <step> [--step <step>...]
      Blocks until the worker settles; prints its state and the end of its
      screen (its final answer). Use it to monitor before judging the work.
      With several --step flags it returns as soon as the first of them
      settles and prints which one; call it again with the steps still open.
      Command steps (their intent starts with "shell:") are settled by
      Lassie from their exit code — never report them. Outside a parallel
      group, start-step runs them to the end: do not wait, just continue.
      Inside a parallel group, start-step returns at once and the command
      runs on: wait-step prints succeeded or failed when it is done.

lassie coordinator report-step --run {{RUN_ID}} --step <step> --status succeeded|failed --summary "<what happened>" [--rewind-to <step>]
      Your judgment of the step. The last report finishes the run.
      A finished run is settled: its worktree must not be edited, but your
      session keeps running and shell commands (including the lassie CLI)
      still work. If the user messages you afterwards, answer questions
      about the finished run from what you already know; a request for new
      work is yours to act on: submit a new run with
      lassie run --project <this run's project> [-w <workflow>] [--title
      "..."] "<task>" and tell the user it is queued.
      --status failed ends the run as failed unless --rewind-to <earlier-step>
      rewinds the plan back to that step (valid only with --status failed,
      bounded by the target step's max_attempts circuit breaker).
      In a parallel group, a report never ends the run by itself: when the
      last step of the group settles, any failed step fails the group and
      the run. To retry, pass --rewind-to on the report of the group's last
      open step; the target is the group id (all its steps run again) or an
      earlier step, never a single step of a group. Wait for the group's
      command steps first, so that last report is yours.

lassie coordinator request-user --run {{RUN_ID}} --question "<what you need>"
      The run waits for the user; you will receive the answer as a new
      message. You can then continue.

lassie coordinator add-artifact --run {{RUN_ID}} [--step <step>] --file <path> [--file <path>...]
      Keeps files as artifacts the user opens from the run card: a plan to
      review, screenshots, videos, reports. Lassie copies them, so they
      survive the worktree. With --step they belong to that step (it must
      have started); a step shows only the artifacts of its latest attempt.
      Without --step they belong to the run. Adding a file with the same
      name again replaces it. Works at any time, also after the run
      settled. Ask workers to save such files in the run directory and to
      give you their paths.

The run facts list the run's artifacts with their paths, including the
files the user attached to the task: read them (images too) and pass the
paths a worker needs in its briefing.

Sequence: read the run facts below, select the workflow if needed, then for
each step in order: start-step, wait-step, inspect the work (read the diff,
run the checks), report-step. For a parallel group, start every step of the
group first, then wait-step with every open step of the group, inspect and
report the one that settled, and repeat with the rest; move past the group
only once all its steps have settled. The run must end through a report.
Do not stop early: when you have nothing pending, the run is either
reported or asked for.
