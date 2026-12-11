---- MODULE Allowance ----
EXTENDS Naturals, FiniteSets, TLC

\* Abstract model of the ERC-20 allowance state machine: Approve and the
\* atomic primitives behind IncreaseAllowance / DecreaseAllowance /
\* TransferFrom in internal/domain/token/service_approve.go,
\* service_transfer.go and internal/infra/sqlite/token_approvals.go.
\*
\* I3: 0 <= allowance[owner][spender] <= MaxInt64. MaxAllowance abstracts
\* MaxInt64; TLC needs a small bound, so the cfg also caps amounts at
\* MaxAmount <= MaxAllowance, mirroring ValidateAmount (1..MaxInt64).
\*
\* Abstraction boundary:
\* - The allowances table has no row until an approval writes one. For I3 a
\*   missing row behaves exactly like amount 0: GetApproval returns nil and
\*   TryDeductApproval rejects any positive deduction, so the model maps
\*   "absent" to 0. The first-touch decrement that inserts a 0 row is the
\*   Decrease action applied to 0.
\* - Only successful calls are modelled as transitions. A failed call (zero
\*   or oversized amount, insufficient allowance, missing token, bad
\*   signature) rolls back and leaves the allowance unchanged, which is a
\*   stutter of this model.
\* - Balances, supply, nonce, signatures, token existence, expiry and audit
\*   events are outside this model; balance/supply conservation is covered by
\*   Token.tla.
\*
\* Inductive argument: Init has 0 everywhere. Approve writes amount in
\* 1..MaxAmount, hence inside 0..MaxAllowance. Increase clamps the sum at
\* MaxAllowance; Decrease clamps the difference at 0; TransferFrom subtracts
\* only when the current allowance covers amount. So 0 <= allowance <=
\* MaxAllowance is inductive over Next.
CONSTANTS Actors, MaxAllowance, MaxAmount

\* ValidateAmount caps every amount at MaxInt64, so an amount can never
\* exceed the ceiling it is clamped against. TLC checks this assumption.
ASSUME MaxAmount <= MaxAllowance

VARIABLES allowance

vars == <<allowance>>

TypeOK ==
    allowance \in [Actors -> [Actors -> 0..MaxAllowance]]

Init ==
    allowance = [owner \in Actors |-> [spender \in Actors |-> 0]]

Approve(owner, spender, amount) ==
    /\ owner \in Actors
    /\ spender \in Actors
    /\ amount \in 1..MaxAmount
    \* SaveApproval inserts or replaces the row with exactly amount.
    /\ allowance' = [allowance EXCEPT ![owner][spender] = amount]

Increase(owner, spender, amount) ==
    /\ owner \in Actors
    /\ spender \in Actors
    /\ amount \in 1..MaxAmount
    \* TryAdjustApproval(+amount): MIN(MaxInt64, MAX(0, current + amount)).
    /\ LET current == allowance[owner][spender]
       IN allowance' = [allowance EXCEPT ![owner][spender] =
              IF current + amount >= MaxAllowance
              THEN MaxAllowance
              ELSE current + amount]

Decrease(owner, spender, amount) ==
    /\ owner \in Actors
    /\ spender \in Actors
    /\ amount \in 1..MaxAmount
    \* TryAdjustApproval(-amount): MAX(0, current - amount), including the
    \* first-touch INSERT branch that must clamp to 0 (ISS-022 class).
    /\ LET current == allowance[owner][spender]
       IN allowance' = [allowance EXCEPT ![owner][spender] =
              IF current <= amount THEN 0 ELSE current - amount]

TransferFrom(owner, spender, amount) ==
    /\ owner \in Actors
    /\ spender \in Actors
    /\ amount \in 1..MaxAmount
    \* TryDeductApproval's conditional UPDATE: only a sufficient allowance
    \* is debited; otherwise the whole transaction rolls back (stutter).
    /\ allowance[owner][spender] >= amount
    /\ allowance' = [allowance EXCEPT ![owner][spender] =
           allowance[owner][spender] - amount]

Next ==
    \/ \E owner, spender \in Actors, amount \in 1..MaxAmount:
           Approve(owner, spender, amount)
    \/ \E owner, spender \in Actors, amount \in 1..MaxAmount:
           Increase(owner, spender, amount)
    \/ \E owner, spender \in Actors, amount \in 1..MaxAmount:
           Decrease(owner, spender, amount)
    \/ \E owner, spender \in Actors, amount \in 1..MaxAmount:
           TransferFrom(owner, spender, amount)

Spec == Init /\ [][Next]_vars

NonNegative ==
    \A owner, spender \in Actors: allowance[owner][spender] >= 0

WithinMax ==
    \A owner, spender \in Actors: allowance[owner][spender] <= MaxAllowance

Inv == TypeOK /\ NonNegative /\ WithinMax

====
