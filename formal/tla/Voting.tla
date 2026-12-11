---- MODULE Voting ----
EXTENDS Naturals, FiniteSets, TLC

\* Abstract model of app/votingapp CastVote + infra/sqlite session claims.
\* A ballot is a triple <<voter, session, candidate>>. The session claim set
\* is the model of session_vote_claims' (session_id, voter_pk) primary key.
CONSTANTS Voters, Candidates, Sessions

VARIABLES status, claims, ballots, tally, frozen

vars == <<status, claims, ballots, tally, frozen>>

TypeOK ==
    /\ status \in [Sessions -> {"draft", "active", "ended"}]
    /\ claims \subseteq Sessions \X Voters
    /\ ballots \subseteq Voters \X Sessions \X Candidates
    /\ tally \in [Candidates -> [Sessions -> 0..Cardinality(Voters)]]
    /\ frozen \in [Sessions -> SUBSET (Voters \X Sessions \X Candidates)]

Init ==
    /\ status = [s \in Sessions |-> "draft"]
    /\ claims = {}
    /\ ballots = {}
    /\ tally = [c \in Candidates |-> [s \in Sessions |-> 0]]
    /\ frozen = [s \in Sessions |-> {}]

Start(s) ==
    /\ s \in Sessions
    /\ status[s] = "draft"
    /\ status' = [status EXCEPT ![s] = "active"]
    /\ UNCHANGED <<claims, ballots, tally, frozen>>

End(s) ==
    /\ s \in Sessions
    /\ status[s] = "active"
    /\ status' = [status EXCEPT ![s] = "ended"]
    /\ frozen' = [frozen EXCEPT ![s] = {b \in ballots : b[2] = s}]
    /\ UNCHANGED <<claims, ballots, tally>>

Cast(v, s, c) ==
    /\ v \in Voters
    /\ s \in Sessions
    /\ c \in Candidates
    /\ status[s] = "active"
    /\ <<s, v>> \notin claims
    /\ claims' = claims \cup {<<s, v>>}
    /\ ballots' = ballots \cup {<<v, s, c>>}
    /\ tally' = [tally EXCEPT ![c][s] = @ + 1]
    /\ UNCHANGED <<status, frozen>>

Next ==
    \/ \E s \in Sessions: Start(s)
    \/ \E s \in Sessions: End(s)
    \/ \E v \in Voters, s \in Sessions, c \in Candidates: Cast(v, s, c)

Spec == Init /\ [][Next]_vars

ClaimsMatch ==
    claims = {<<b[2], b[1]>> : b \in ballots}

OneBallotPerVoterSession ==
    \A b1, b2 \in ballots:
        (b1[1] = b2[1] /\ b1[2] = b2[2]) => b1[3] = b2[3]

TallyMatches ==
    tally = [c \in Candidates |->
        [s \in Sessions |->
            Cardinality({b \in ballots : b[2] = s /\ b[3] = c})]]

DraftHasNoBallots ==
    \A s \in Sessions:
        status[s] = "draft" => \A b \in ballots: b[2] /= s

\* End freezes the session's ballot set. A Cast action that somehow kept
\* running after End would grow balls without growing frozen[s], so this
\* state invariant is the "no votes after End" check.
FrozenBallots ==
    \A s \in Sessions:
        status[s] = "ended" => {b \in ballots : b[2] = s} = frozen[s]

Inv == TypeOK /\ ClaimsMatch /\ OneBallotPerVoterSession /\ TallyMatches /\ DraftHasNoBallots /\ FrozenBallots

====
