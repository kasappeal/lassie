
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

lassie coordinator wait-step --run {{RUN_ID}} --step <step>
      Blocks until the worker settles; prints its state and the end of its
      screen (its final answer). Use it to monitor before judging the work.
      Command steps (their intent starts with "shell:") need none of this:
      start-step executes and settles them itself — do not wait for them or
      report them, just continue.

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

lassie coordinator request-user --run {{RUN_ID}} --question "<what you need>"
      The run waits for the user; you will receive the answer as a new
      message. You can then continue.

Sequence: read the run facts below, select the workflow if needed, then for
each step in order: start-step, wait-step, inspect the work (read the diff,
run the checks), report-step. The run must end through a report. Do not stop
early: when you have nothing pending, the run is either reported or asked
for.
