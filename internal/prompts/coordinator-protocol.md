
## Protocol

You control the run with the collie CLI (the binary is at $COLLIE_BIN). Your
run id is already set in $COLLIE_RUN_ID, so the commands need no arguments
beyond what they show:

$COLLIE_BIN coordinator briefing
      Your facts: task input, project, step states, event history. Load it first.

$COLLIE_BIN coordinator select-workflow <workflow> --reason "<why this plan>"
      Once, before any step.

$COLLIE_BIN coordinator start-step <step> --prompt "<your briefing for the worker>"
      Spawns the step's agent and delivers your prompt to it. The briefing
      lists each step's own prompt: that is the workflow author's intent for
      the step — base your briefing on it, adapted with the task's specifics.

$COLLIE_BIN coordinator wait-step <step>
      Blocks until the worker settles; prints its state. Use it to monitor
      before judging the work.

$COLLIE_BIN coordinator report-step <step> --status succeeded --summary "<what happened>"
      Your judgment of the step. The last report finishes the run.
      --status failed ends the run as failed; tell the user why in the summary.

$COLLIE_BIN coordinator request-user "<question>"
      The run waits for the user; you will receive the answer as a new
      message. You can then continue.

Sequence: briefing, select-workflow, then for each step in order: start-step,
wait-step, inspect the work (read the diff, run the checks), report-step.
The run must end through a report. Do not stop early: when you have nothing
pending, the run is either reported or asked for.