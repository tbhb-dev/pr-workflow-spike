\* SPDX-License-Identifier: Apache-2.0
\* Copyright Tony Burns

---------------------------- MODULE PRWorkflow ----------------------------
(***************************************************************************)
(* The PR workflow of the loops design (P, Q, K) at the size of one run:   *)
(* one issue, one PR, four run slots (a run key is single use), three      *)
(* heads. Parts: intake and start rules (signal-with-start, Build id,      *)
(* PR id), cap and host lease of a run, the PR stages (fix, review,        *)
(* merge), and the main step after the merge (round 7).                    *)
(*                                                                         *)
(* One boolean constant per seeded bug. All FALSE is the design (with the  *)
(* fixes F17, F24 and the round 5c identity rule); the baseline passes     *)
(* every property. Each Bug* constant re-creates one known failure.        *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Runs,          \* run slots; each key is used at most once
    CapMax,        \* runs holding a cap reservation at once
    LeaseMax,      \* runs holding a host lease at once
    FixLimit,      \* MAX_CI_FIXES: 2 in the design (P caps), 3 in the spike (F16)
    MaxHeads,      \* heads the PR can have (1..MaxHeads)
    MaxTerm,       \* how many runs an operator may terminate
    Phase,         \* "all" (intake to main), "cap" (PR open, CI red), "main" (just merged)
    BugF17, BugF22, BugF22App, BugF24, BugRace, BugReuse, BugRevert, BugRerunAll

ASSUME /\ Phase \in {"all", "cap", "main"} /\ BugF22App \in BOOLEAN
       /\ {BugF17, BugF22, BugF24, BugRace, BugReuse, BugRevert, BugRerunAll} \subseteq BOOLEAN

RunSym == Permutations(Runs)
NoRun == "none"
FlakeClasses == {"flake"}      \* failure classes that can be flakes (runner fault, timeout)
AllClasses == {"flake", "det"} \* "det": a module over its size limit, a deterministic test failure

VARIABLES
    \* ---- intake, Build and PR start
    dpc,           \* Ready deliveries 1..2: "pending" | "sawNone" | "done"
    iStarting,     \* Intake executions that have not yet tried to start a Build
    iBuilding,     \* Intake executions waiting on their Build
    buildLive, buildEver,
    ppc,           \* PR start sources 1 (adopt_run) and 2 (opened event): same states
    prOpened,      \* PRs opened for the issue
    prLive,        \* live pr/<n> executions
    \* ---- runs, cap and lease
    runSt,         \* "free" | "pending" | "reserved" | "leased" | "running" | "done" | "terminated"
    runKind,       \* "none" | "build" | "fix" | "review"
    runHead,       \* the head a fix or review run was started for
    launched,      \* the agent really started (F17)
    capHeld, leaseHeld, nTerm,
    emitted,       \* verdict a review run emitted: "none" | "GO" | "BLOCK"
    sigs,          \* verdict signals in flight: set of <<run, verdict>>
    \* ---- the PR parent
    stage,         \* "idle" | "watch" | "fixing" | "reviewing" | "merging" | "merged" | "failed"
    failReason,
    ghHead, ci, author,
    fixes, activeRun,
    goHead, blockHead,   \* the head the workflow believes a GO / BLOCK judged (0 = none)
    pendingMerge, merged,
    \* ---- main step
    mainStage,     \* "none" | "wait" | "fixing" | "done" | "incident"
    mainSt,        \* "none" | "pending" | "green" | "red"
    mainClass, firstClass, reruns, mainTries, revertedBy

vars == <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive,
          runSt, runKind, runHead, launched, capHeld, leaseHeld, nTerm, emitted, sigs,
          stage, failReason, ghHead, ci, author, fixes, activeRun, goHead, blockHead,
          pendingMerge, merged,
          mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

Heads == 1..MaxHeads
Live(r) == runSt[r] \in {"pending", "reserved", "leased", "running"}
Ended(r) == runSt[r] \in {"done", "terminated"}
FreeRun == {r \in Runs : runSt[r] = "free"}

Init ==
    /\ dpc = [d \in 1..2 |-> IF Phase = "all" THEN "pending" ELSE "done"]
    /\ iStarting = 0 /\ iBuilding = 0 /\ buildLive = 0
    /\ buildEver = (IF Phase = "all" THEN 0 ELSE 1)
    /\ ppc = [s \in 1..2 |-> IF Phase = "all" THEN "idle" ELSE "done"]
    /\ prOpened = (IF Phase = "all" THEN 0 ELSE 1)
    /\ prLive = (IF Phase = "all" THEN 0 ELSE 1)
    /\ runSt = [r \in Runs |-> "free"]
    /\ runKind = [r \in Runs |-> "none"]
    /\ runHead = [r \in Runs |-> 0]
    /\ launched = [r \in Runs |-> FALSE]
    /\ capHeld = {} /\ leaseHeld = {} /\ nTerm = 0
    /\ emitted = [r \in Runs |-> "none"]
    /\ sigs = {}
    /\ stage = (CASE Phase = "all" -> "idle" [] Phase = "cap" -> "watch" [] OTHER -> "merged")
    /\ failReason = "none"
    /\ ghHead = (IF Phase = "all" THEN 0 ELSE 1)
    /\ ci = [h \in Heads |-> "pending"]
    /\ author = [h \in Heads |-> NoRun]
    /\ fixes = 0 /\ activeRun = NoRun
    /\ goHead = 0 /\ blockHead = 0 /\ pendingMerge = 0
    /\ merged = (IF Phase = "main" THEN 1 ELSE 0)
    /\ mainStage = "none"
    /\ mainSt = "none"
    /\ mainClass = "none" /\ firstClass = "none" /\ reruns = 0 /\ mainTries = 0 /\ revertedBy = "none"

-------------------------------------------------------------------------
(* Intake: the router gets a Ready delivery and starts the Intake workflow *)
(* by ID. Design: one atomic start-or-signal (the server refuses a second  *)
(* live start of an ID). BugRace: a read, then a separate start.           *)

DeliverAtomic(d) ==
    /\ ~BugRace /\ dpc[d] = "pending"
    /\ dpc' = [dpc EXCEPT ![d] = "done"]
    /\ IF iStarting + iBuilding = 0
          THEN iStarting' = iStarting + 1
          ELSE iStarting' = iStarting
    /\ UNCHANGED <<iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead, launched,
                   capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

DeliverCheck(d) ==
    /\ BugRace /\ dpc[d] = "pending"
    /\ dpc' = [dpc EXCEPT ![d] = IF iStarting + iBuilding = 0 THEN "sawNone" ELSE "done"]
    /\ UNCHANGED <<iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead, launched,
                   capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

DeliverStart(d) ==
    /\ BugRace /\ dpc[d] = "sawNone"
    /\ dpc' = [dpc EXCEPT ![d] = "done"]
    /\ iStarting' = iStarting + 1
    /\ UNCHANGED <<iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead, launched,
                   capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

\* Intake starts the Build child and its run. Design: Build id is reject-duplicate, so a Build for this
\* issue starts once, ever. As built (BugReuse): the id is unique only among live executions. BugRace:
\* no uniqueness check at all.
BuildAllowed ==
    CASE BugRace -> TRUE
      [] BugReuse -> buildLive = 0
      [] OTHER -> buildEver = 0

IntakeBuild ==
    /\ iStarting > 0
    /\ iStarting' = iStarting - 1
    /\ IF BuildAllowed /\ FreeRun # {}
          THEN \E r \in FreeRun :
                  /\ runSt' = [runSt EXCEPT ![r] = "pending"]
                  /\ runKind' = [runKind EXCEPT ![r] = "build"]
                  /\ buildLive' = buildLive + 1
                  /\ buildEver' = buildEver + 1
                  /\ iBuilding' = iBuilding + 1
          ELSE /\ UNCHANGED <<runSt, runKind, buildLive, buildEver, iBuilding>>
    /\ UNCHANGED <<dpc, ppc, prOpened, prLive, runHead, launched, capHeld, leaseHeld, nTerm, emitted, sigs,
                   stage, failReason, ghHead, ci, author, fixes, activeRun, goHead, blockHead, pendingMerge,
                   merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

\* The Build ends when its run ends. A launched run opened the PR.
BuildEnd(r) ==
    /\ runKind[r] = "build" /\ Ended(r) /\ runHead[r] = 0
    /\ runHead' = [runHead EXCEPT ![r] = -1]            \* -1: result consumed
    /\ buildLive' = buildLive - 1
    /\ iBuilding' = iBuilding - 1
    /\ IF launched[r]
          THEN /\ prOpened' = prOpened + 1
               /\ IF ghHead = 0
                     THEN /\ ghHead' = 1 /\ author' = [author EXCEPT ![1] = r]
                     ELSE UNCHANGED <<ghHead, author>>
               /\ ppc' = [s \in 1..2 |-> IF ppc[s] = "idle" THEN "pending" ELSE ppc[s]]
          ELSE UNCHANGED <<prOpened, ghHead, author, ppc>>
    /\ UNCHANGED <<dpc, iStarting, buildEver, prLive, runSt, runKind, launched, capHeld, leaseHeld, nTerm,
                   emitted, sigs, stage, failReason, ci, fixes, activeRun, goHead, blockHead, pendingMerge,
                   merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

\* PR start by the two sources. Design: signal-with-start, use-existing (atomic). BugRace: read, then start.
PrStartAtomic(s) ==
    /\ ~BugRace /\ ppc[s] = "pending" /\ stage \in {"idle", "watch", "fixing", "reviewing", "merging"}
    /\ ppc' = [ppc EXCEPT ![s] = "done"]
    /\ IF prLive = 0
          THEN /\ prLive' = 1 /\ stage' = "watch"
          ELSE UNCHANGED <<prLive, stage>>
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, prOpened, runSt, runKind, runHead, launched,
                   capHeld, leaseHeld, nTerm, emitted, sigs, failReason, ghHead, ci, author, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

PrCheck(s) ==
    /\ BugRace /\ ppc[s] = "pending"
    /\ ppc' = [ppc EXCEPT ![s] = IF prLive = 0 THEN "sawNone" ELSE "done"]
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

PrStartRace(s) ==
    /\ BugRace /\ ppc[s] = "sawNone"
    /\ ppc' = [ppc EXCEPT ![s] = "done"]
    /\ prLive' = prLive + 1
    /\ stage' = IF stage = "idle" THEN "watch" ELSE stage
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, prOpened, runSt, runKind, runHead, launched,
                   capHeld, leaseHeld, nTerm, emitted, sigs, failReason, ghHead, ci, author, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

-------------------------------------------------------------------------
(* Runs: cap reservation, host lease, launch, end, termination, sweep.     *)

RunReserve(r) ==
    /\ runSt[r] = "pending" /\ Cardinality(capHeld) < CapMax
    /\ capHeld' = capHeld \cup {r} /\ runSt' = [runSt EXCEPT ![r] = "reserved"]
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runKind, runHead,
                   launched, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

RunLease(r) ==
    /\ runSt[r] = "reserved" /\ Cardinality(leaseHeld) < LeaseMax
    /\ leaseHeld' = leaseHeld \cup {r} /\ runSt' = [runSt EXCEPT ![r] = "leased"]
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runKind, runHead,
                   launched, capHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

RunLaunch(r) ==
    /\ runSt[r] = "leased"
    /\ runSt' = [runSt EXCEPT ![r] = "running"]
    /\ launched' = [launched EXCEPT ![r] = TRUE]
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runKind, runHead,
                   capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

\* A launch refusal (F17): the run ends and frees what it holds, and no agent ever ran.
RunLaunchRefused(r) ==
    /\ runSt[r] = "leased"
    /\ runSt' = [runSt EXCEPT ![r] = "done"]
    /\ capHeld' = capHeld \ {r} /\ leaseHeld' = leaseHeld \ {r}
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runKind, runHead,
                   launched, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

\* A launched run ends. The run frees cap and lease (the deferred release). A fix run pushed a new head.
RunComplete(r) ==
    /\ runSt[r] = "running"
    /\ runSt' = [runSt EXCEPT ![r] = "done"]
    /\ capHeld' = capHeld \ {r} /\ leaseHeld' = leaseHeld \ {r}
    /\ IF runKind[r] = "fix" /\ ghHead < MaxHeads
          THEN /\ ghHead' = ghHead + 1 /\ author' = [author EXCEPT ![ghHead + 1] = r]
          ELSE UNCHANGED <<ghHead, author>>
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runKind, runHead,
                   launched, nTerm, emitted, sigs, stage, failReason, ci, fixes, activeRun, goHead, blockHead,
                   pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

\* An operator terminates a run by hand. The deferred release never runs (F24).
Terminate(r) ==
    /\ Live(r) /\ nTerm < MaxTerm
    /\ runSt' = [runSt EXCEPT ![r] = "terminated"] /\ nTerm' = nTerm + 1
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runKind, runHead,
                   launched, capHeld, leaseHeld, emitted, sigs, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries, revertedBy>>

\* The fix for F24: the cap and the lease sweep drop what a terminated run holds. BugF24: no sweep.
Sweep(r) ==
    /\ ~BugF24 /\ runSt[r] = "terminated" /\ (r \in capHeld \/ r \in leaseHeld)
    /\ capHeld' = capHeld \ {r} /\ leaseHeld' = leaseHeld \ {r}
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

-------------------------------------------------------------------------
(* The world: CI results, pushes, review verdicts from running review runs *)

CIResult(h) ==
    /\ h <= ghHead /\ ci[h] = "pending"
    /\ \E v \in {"red", "green"} : ci' = [ci EXCEPT ![h] = v]
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, author, fixes,
                   activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass,
                   reruns, mainTries, revertedBy>>

\* Someone pushes to the PR branch (a human, or a rebase): the head moves.
ExtPush ==
    /\ ghHead >= 1 /\ ghHead < MaxHeads /\ stage \in {"watch", "fixing", "reviewing", "merging"}
    /\ ghHead' = ghHead + 1 /\ author' = [author EXCEPT ![ghHead + 1] = "ext"]
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ci, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

\* Any running run reports a verdict through the agent API, as its own identity. A fix or a stale review
\* run can report too: the API only checks that the run is live.
RunVerdict(r) ==
    /\ runSt[r] = "running" /\ emitted[r] = "none" /\ runKind[r] \in {"fix", "review"}
    /\ \E v \in {"GO", "BLOCK"} :
          /\ emitted' = [emitted EXCEPT ![r] = v]
          /\ sigs' = sigs \cup {<<r, v>>}
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, stage, failReason, ghHead, ci, author, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

-------------------------------------------------------------------------
(* The PR parent                                                           *)

PRAlive == prLive >= 1 /\ stage \notin {"idle", "merged", "failed"}

StartRun(kind, r, h) ==
    /\ runSt' = [runSt EXCEPT ![r] = "pending"]
    /\ runKind' = [runKind EXCEPT ![r] = kind]
    /\ runHead' = [runHead EXCEPT ![r] = h]
    /\ activeRun' = r

WfFix ==
    /\ PRAlive /\ stage = "watch" /\ activeRun = NoRun /\ fixes < FixLimit
    /\ \/ (ci[ghHead] = "red") \/ (blockHead = ghHead)
    /\ \E r \in FreeRun :
          /\ StartRun("fix", r, ghHead)
          /\ fixes' = fixes + 1
          /\ stage' = "fixing"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, launched, capHeld,
                   leaseHeld, nTerm, emitted, sigs, failReason, ghHead, ci, author, goHead, blockHead,
                   pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

WfFixLimit ==
    /\ PRAlive /\ stage = "watch" /\ activeRun = NoRun /\ fixes >= FixLimit
    /\ \/ (ci[ghHead] = "red") \/ (blockHead = ghHead)
    /\ stage' = "failed" /\ failReason' = "fixlimit"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, ghHead, ci, author, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

\* The fix child ended. A run that never launched is not a spent fix (F17); BugF17 counts it.
WfFixEnd ==
    /\ stage = "fixing" /\ activeRun # NoRun /\ Ended(activeRun) /\ runKind[activeRun] = "fix"
    /\ fixes' = IF launched[activeRun] \/ BugF17 THEN fixes ELSE fixes - 1
    /\ activeRun' = NoRun /\ stage' = "watch"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, failReason, ghHead, ci, author, goHead,
                   blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries,
                   revertedBy>>

WfReview ==
    /\ PRAlive /\ stage = "watch" /\ activeRun = NoRun
    /\ ci[ghHead] = "green" /\ goHead # ghHead /\ blockHead # ghHead
    /\ \E r \in FreeRun :
          /\ StartRun("review", r, ghHead)
          /\ stage' = "reviewing"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, launched, capHeld,
                   leaseHeld, nTerm, emitted, sigs, failReason, ghHead, ci, author, fixes, goHead, blockHead,
                   pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

\* The workflow takes a verdict signal. Round 5c: only the identity bound to this PR's review step, for the
\* head that step was started for, counts. BugF22: any live run's verdict counts, for the head read now.
Accepts(s) ==
    \/ BugF22
    \/ /\ runKind[s[1]] = "review" /\ s[1] = activeRun /\ stage = "reviewing"

WfTakeSignal(s) ==
    /\ s \in sigs /\ PRAlive
    /\ sigs' = sigs \ {s}
    /\ IF Accepts(s)
          THEN LET h == IF BugF22 THEN ghHead ELSE runHead[s[1]]
               IN /\ goHead' = IF s[2] = "GO" THEN h ELSE goHead
                  /\ blockHead' = IF s[2] = "BLOCK" THEN h ELSE blockHead
          ELSE UNCHANGED <<goHead, blockHead>>
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, stage, failReason, ghHead, ci, author, fixes,
                   activeRun, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries,
                   revertedBy>>

\* The review step ends: a verdict took it (the run is cancelled and frees what it holds), or the run ended.
WfReviewEnd ==
    /\ stage = "reviewing" /\ activeRun # NoRun
    /\ \/ Ended(activeRun)
       \/ (goHead = runHead[activeRun] \/ blockHead = runHead[activeRun])
    /\ IF Live(activeRun)
          THEN /\ runSt' = [runSt EXCEPT ![activeRun] = "done"]
               /\ capHeld' = capHeld \ {activeRun} /\ leaseHeld' = leaseHeld \ {activeRun}
          ELSE UNCHANGED <<runSt, capHeld, leaseHeld>>
    /\ activeRun' = NoRun /\ stage' = "watch"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runKind, runHead,
                   launched, nTerm, emitted, sigs, failReason, ghHead, ci, author, fixes, goHead, blockHead,
                   pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

\* MergePR with --expect-head: issue it for the judged head, and GitHub refuses if the head has moved.
WfMerge ==
    /\ PRAlive /\ stage = "watch" /\ activeRun = NoRun
    /\ ~BugF22App /\ goHead # 0 /\ goHead = ghHead /\ ci[ghHead] = "green"
    /\ pendingMerge' = goHead /\ stage' = "merging"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, failReason, ghHead, ci, author, fixes,
                   activeRun, goHead, blockHead, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

GhMerge ==
    /\ stage = "merging"
    /\ IF ghHead = pendingMerge
          THEN /\ merged' = pendingMerge /\ stage' = "merged" /\ prLive' = 0 /\ goHead' = goHead
          ELSE /\ stage' = "watch" /\ UNCHANGED <<merged, prLive>> /\ goHead' = 0
    /\ pendingMerge' = 0
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, runSt, runKind, runHead, launched,
                   capHeld, leaseHeld, nTerm, emitted, sigs, failReason, ghHead, ci, author, fixes, activeRun,
                   blockHead, mainStage, mainSt, mainClass, firstClass, reruns, mainTries, revertedBy>>

\* A stuck PR: no run is free for the next step.
WfNoRuns ==
    /\ PRAlive /\ stage = "watch" /\ activeRun = NoRun /\ FreeRun = {}
    /\ \/ (ci[ghHead] = "green" /\ goHead # ghHead /\ blockHead # ghHead)
       \/ (fixes < FixLimit /\ (ci[ghHead] = "red" \/ blockHead = ghHead))
    /\ stage' = "failed" /\ failReason' = "runs" /\ prLive' = 0
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, ghHead, ci, author, fixes, activeRun,
                   goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

-------------------------------------------------------------------------
(* The main step (round 7): after the merge, wait for main's CI.          *)

MainStart ==
    /\ stage = "merged" /\ mainStage = "none"
    /\ mainStage' = "wait" /\ mainSt' = "pending"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainClass, firstClass, reruns,
                   mainTries, revertedBy>>

MainResult ==
    /\ mainSt = "pending"
    /\ \/ /\ mainSt' = "green" /\ mainStage' = "done" /\ UNCHANGED <<mainClass, firstClass>>
       \/ \E c \in AllClasses :
             /\ mainSt' = "red" /\ mainClass' = c
             /\ firstClass' = IF reruns = 0 THEN c ELSE firstClass
             /\ UNCHANGED mainStage
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, reruns, mainTries, revertedBy>>

CanRerun == reruns = 0 /\ (mainClass \in FlakeClasses \/ BugRerunAll)

WfMainRerun ==
    /\ mainStage = "wait" /\ mainSt = "red" /\ CanRerun
    /\ reruns' = reruns + 1 /\ mainSt' = "pending"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainClass, firstClass,
                   mainTries, revertedBy>>

\* Fix forward: reopen the issue and start an expedite fix run from main. Never a revert.
WfMainFix ==
    /\ mainStage = "wait" /\ mainSt = "red" /\ ~CanRerun /\ ~BugRevert
    /\ mainStage' = "fixing"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainSt, mainClass, firstClass,
                   reruns, mainTries, revertedBy>>

WfAutoRevert ==
    /\ BugRevert /\ mainStage = "wait" /\ mainSt = "red" /\ ~CanRerun /\ revertedBy = "none"
    /\ revertedBy' = "wf" /\ mainStage' = "done"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainSt, mainClass, firstClass,
                   reruns, mainTries>>

\* The expedite fix run ends: merged (main is green again), or failed. The second failure opens an incident.
MainFixOutcome ==
    /\ mainStage = "fixing"
    /\ \/ /\ mainSt' = "green" /\ mainStage' = "done" /\ UNCHANGED mainTries
       \/ /\ mainTries' = mainTries + 1
          /\ mainStage' = IF mainTries + 1 >= 2 THEN "incident" ELSE "fixing"
          /\ UNCHANGED mainSt
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainClass, firstClass, reruns,
                   revertedBy>>

\* The time box on the fix ends without a merged fix.
MainTimeBox ==
    /\ mainStage = "fixing" /\ mainStage' = "incident"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainSt, mainClass, firstClass,
                   reruns, mainTries, revertedBy>>

\* Only a person (or coord) may revert, and only once the incident is open.
HumanRevert ==
    /\ mainStage = "incident" /\ revertedBy = "none"
    /\ revertedBy' = "human"
    /\ UNCHANGED <<dpc, iStarting, iBuilding, buildLive, buildEver, ppc, prOpened, prLive, runSt, runKind, runHead,
                   launched, capHeld, leaseHeld, nTerm, emitted, sigs, stage, failReason, ghHead, ci, author,
                   fixes, activeRun, goHead, blockHead, pendingMerge, merged, mainStage, mainSt, mainClass,
                   firstClass, reruns, mainTries>>

-------------------------------------------------------------------------
Next ==
    \/ \E d \in 1..2 : DeliverAtomic(d) \/ DeliverCheck(d) \/ DeliverStart(d)
    \/ IntakeBuild
    \/ \E r \in Runs : BuildEnd(r) \/ RunReserve(r) \/ RunLease(r) \/ RunLaunch(r) \/ RunLaunchRefused(r)
                       \/ RunComplete(r) \/ Terminate(r) \/ Sweep(r) \/ RunVerdict(r)
    \/ \E s \in 1..2 : PrStartAtomic(s) \/ PrCheck(s) \/ PrStartRace(s)
    \/ \E h \in Heads : CIResult(h)
    \/ ExtPush
    \/ WfFix \/ WfFixLimit \/ WfFixEnd \/ WfReview \/ WfReviewEnd \/ WfMerge \/ GhMerge \/ WfNoRuns
    \/ \E s \in sigs : WfTakeSignal(s)
    \/ MainStart \/ MainResult \/ WfMainRerun \/ WfMainFix \/ WfAutoRevert \/ MainFixOutcome \/ MainTimeBox
    \/ HumanRevert

\* Fairness: everything the system and the world are obliged to do. Not fair: Terminate, ExtPush,
\* RunLaunchRefused, HumanRevert (they may or may not happen).
Progress ==
    \/ \E d \in 1..2 : DeliverAtomic(d) \/ DeliverCheck(d) \/ DeliverStart(d)
    \/ IntakeBuild
    \/ \E r \in Runs : BuildEnd(r) \/ RunReserve(r) \/ RunLease(r) \/ RunLaunch(r)
                       \/ RunComplete(r) \/ Sweep(r)
    \/ \E s \in 1..2 : PrStartAtomic(s) \/ PrCheck(s) \/ PrStartRace(s)
    \/ \E h \in Heads : CIResult(h)
    \/ WfFix \/ WfFixLimit \/ WfFixEnd \/ WfReview \/ WfReviewEnd \/ WfMerge \/ GhMerge \/ WfNoRuns
    \/ \E s \in sigs : WfTakeSignal(s)
    \/ MainStart \/ MainResult \/ WfMainRerun \/ WfMainFix \/ WfAutoRevert \/ MainFixOutcome \/ MainTimeBox

Fairness ==
    /\ \A r \in Runs : /\ WF_vars(Sweep(r)) /\ WF_vars(RunReserve(r)) /\ WF_vars(RunLease(r))
                       /\ WF_vars(RunLaunch(r)) /\ WF_vars(RunComplete(r)) /\ WF_vars(BuildEnd(r))
    /\ \A h \in Heads : WF_vars(CIResult(h))
    /\ WF_vars(WfFix) /\ WF_vars(WfFixLimit) /\ WF_vars(WfFixEnd) /\ WF_vars(WfReview)
    /\ WF_vars(WfReviewEnd) /\ WF_vars(WfMerge) /\ WF_vars(GhMerge) /\ WF_vars(WfNoRuns)
    /\ WF_vars(MainStart) /\ WF_vars(MainResult) /\ WF_vars(WfMainRerun) /\ WF_vars(WfMainFix)
    /\ WF_vars(MainFixOutcome) /\ WF_vars(MainTimeBox)

Spec == Init /\ [][Next]_vars /\ Fairness
SafetySpec == Init /\ [][Next]_vars

-------------------------------------------------------------------------
(* Properties                                                              *)

TypeOK ==
    /\ capHeld \subseteq Runs /\ leaseHeld \subseteq Runs
    /\ Cardinality(capHeld) <= CapMax /\ Cardinality(leaseHeld) <= LeaseMax

\* P1, safety: one execution per issue and per PR, no duplicate starts.
UniqueIntake == iStarting + iBuilding <= 1
UniqueBuild == buildLive <= 1 /\ buildEver <= 1       \* Build id is reject-duplicate: one per issue, ever
UniquePR == prLive <= 1
OnePRPerIssue == prOpened <= 1

\* P2, safety: a PR merges only after a GO from a review run bound to that PR's review step, at that head,
\* and the author of the head did not judge it.
MergeNeedsGO ==
    (merged # 0 /\ Phase # "main") =>
        \E r \in Runs : /\ runKind[r] = "review" /\ emitted[r] = "GO" /\ runHead[r] = merged
                        /\ author[merged] # r

\* P3, safety: the fix count is exactly the runs that launched, plus the one in flight (F17).
CountedFix(r) == runKind[r] = "fix" /\ (launched[r] \/ r = activeRun)
FixCountsLaunched == fixes = Cardinality({r \in Runs : CountedFix(r)})
FixLimitIsReal ==
    (stage = "failed" /\ failReason = "fixlimit") =>
        Cardinality({r \in Runs : runKind[r] = "fix" /\ launched[r]}) >= FixLimit

\* P5, safety: never an automatic revert, and reruns only for failure classes that can be flakes.
NoAutoRevert == revertedBy # "wf" /\ (revertedBy = "human" => mainStage = "incident")
RerunOnlyFlakes == reruns > 0 => firstClass \in FlakeClasses

\* P4, liveness: a terminated run eventually frees its cap reservation and host lease (F24).
TerminatedFrees ==
    \A r \in Runs : [](runSt[r] = "terminated" => <>(r \notin capHeld /\ r \notin leaseHeld))
\* P4, liveness consequence: the PR still ends.
PRTerminates == <>(stage \in {"merged", "failed"})

\* P5, liveness: red main eventually leads to a fix merged or an incident.
RedMainResolves == [](mainSt = "red" => <>(mainStage \in {"done", "incident"}))
\* sharper: "done" after a red must mean a fix merged, not a revert.
RedMainEndsByFix == [](mainSt = "red" => <>(mainSt = "green" \/ mainStage = "incident"))

\* Reachability witnesses (expected to be VIOLATED: a counterexample is the witness).
NeverMerged == stage # "merged"
NeverMainFixed == ~(mainStage = "done" /\ firstClass # "none" /\ mainSt = "green")
NeverIncident == mainStage # "incident"
NeverTerminatedFreed == ~(nTerm = 1 /\ \E r \in Runs : runSt[r] = "terminated" /\ r \notin capHeld /\ r \notin leaseHeld)
NeverGoFromRerun == ~(reruns = 1 /\ mainSt = "green")

=========================================================================
