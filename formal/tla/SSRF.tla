---- MODULE SSRF ----
EXTENDS Naturals, FiniteSets, Sequences, TLC

\* Abstract model of the Oracle source SSRF policy (I17): a destination in a
\* blocked address class is rejected at save time, at fetch-time revalidation,
\* for every redirect hop, and at dial time; a trusted operator proxy is the
\* only exception, and it changes only which endpoint the dialer connects to.
\*
\* Mapping to the Go implementation:
\* - AddSource is domain/oracle/service.go AddSource -> validateSourceURL
\*   (scheme/host parse checks plus hostBlocked, which resolves a name).
\* - EditStoredURL is a direct repository/SQL write that bypasses the domain
\*   validator; it models a source URL mutated after it was saved.
\* - StartFetch is oracleapp FetchDataUseCase.executeWithChain ->
\*   oracle.ValidateSourceURL, the fetch-time revalidation of the stored URL.
\* - RedirectTo is one checkRedirectAllowed hop in infra/http/fetcher.go ->
\*   netguard.HostBlocked; the target is validated before the next request.
\* - DialDirect is the guards dialer hook checkDialDestination ->
\*   netguard.ValidateDialAddress on the concrete address net/http resolved.
\* - DialProxy is the trusted-proxy exception: when the transport's Proxy
\*   function selected an operator-configured proxy, checkDialDestination
\*   skips address validation and the dialer connects to the proxy endpoint.
\*
\* Abstraction assumptions:
\* - A URL host resolves to one address per lookup (or to nothing when the
\*   lookup fails). DNS answers with several records, and the order in which
\*   hostBlocked inspects them, are not modelled; the public/private split
\*   across successive lookups models rebinding.
\* - The store is either written through AddSource (validated) or externally
\*   (EditStoredURL). The model does not claim the database rejects blocked
\*   URLs by itself; that is why fetch-time revalidation exists.
\* - Redirect policy details other than destination/scheme (header scoping,
\*   the ten-hop cap) are not modelled; MaxHops bounds the chain instead.
\* - The proxy endpoint is operator configuration (TrustedProxies); a request
\*   URL cannot choose it. What the proxy itself may reach is outside the
\*   model, which is why a proxied request relies on the URL-level checks.
CONSTANTS
    PublicLiteralURL, PrivateLiteralURL, TranslationLiteralURL,
    FlipURL, DeadURL, MalformedURL,
    PublicAddrs, PrivateAddrs, TranslationAddrs, TrustedProxies,
    ProxyAddr, NoAddr, RouteDirect, RouteProxy, MaxHops

URLs == {PublicLiteralURL, PrivateLiteralURL, TranslationLiteralURL,
         FlipURL, DeadURL, MalformedURL}
LiteralURLs == {PublicLiteralURL, PrivateLiteralURL, TranslationLiteralURL}
NameURLs == {FlipURL, DeadURL}
MalformedURLs == {MalformedURL}

Addrs == PublicAddrs \cup PrivateAddrs \cup TranslationAddrs \cup TrustedProxies
BlockedAddrs == PrivateAddrs \cup TranslationAddrs \cup TrustedProxies
AllSeen == Addrs \cup {NoAddr}

Routes == {RouteDirect, RouteProxy}
Phases == {"ready", "fetching", "awaiting", "done", "rejected"}

ASSUME URLClasses ==
    /\ Cardinality(URLs) = 6
    /\ LiteralURLs \cap NameURLs = {}
    /\ LiteralURLs \cap MalformedURLs = {}
    /\ NameURLs \cap MalformedURLs = {}

ASSUME AddrClasses ==
    /\ PublicAddrs \cap PrivateAddrs = {}
    /\ PublicAddrs \cap TranslationAddrs = {}
    /\ PublicAddrs \cap TrustedProxies = {}
    /\ PrivateAddrs \cap TranslationAddrs = {}
    /\ PrivateAddrs \cap TrustedProxies = {}
    /\ TranslationAddrs \cap TrustedProxies = {}
    /\ PublicAddrs /= {}
    /\ PrivateAddrs /= {}
    /\ TranslationAddrs /= {}
    /\ TrustedProxies /= {}
    /\ ProxyAddr \in TrustedProxies
    /\ NoAddr \notin Addrs

ASSUME Bounds == MaxHops \in Nat /\ MaxHops >= 1

\* The addresses one lookup may return. A dead name returns nothing; a
\* malformed URL is never resolved at all.
AddrChoices(u) ==
    IF u = PublicLiteralURL THEN PublicAddrs
    ELSE IF u = PrivateLiteralURL THEN PrivateAddrs
    ELSE IF u = TranslationLiteralURL THEN TranslationAddrs
    ELSE IF u = FlipURL THEN PublicAddrs \cup PrivateAddrs \cup TranslationAddrs
    ELSE {}

\* What a lookup step may observe. Literal URLs are parsed, never looked up,
\* so they do not get the "lookup failed" sentinel; a name can fail.
LookupChoices(u) ==
    IF u \in LiteralURLs THEN AddrChoices(u)
    ELSE AddrChoices(u) \cup {NoAddr}

\* Domain validator (save and fetch revalidation share this policy): malformed
\* URL refused; a blocked literal or blocked lookup answer refused; a lookup
\* that returned no address is allowed, because an unreachable name cannot be
\* a conduit to internal space (hostBlocked's documented choice).
SaveOK(u, a) ==
    /\ u \notin MalformedURLs
    /\ \/ a = NoAddr /\ u \in NameURLs
       \/ a \in AddrChoices(u) /\ a \notin BlockedAddrs

FetchOK(u, a) == SaveOK(u, a)

\* Redirect policy (checkRedirectAllowed -> HostBlocked): scheme/parse failure
\* and a lookup failure both refuse the hop; a blocked answer is refused.
RedirectOK(u, a) ==
    /\ u \notin MalformedURLs
    /\ a /= NoAddr
    /\ a \in AddrChoices(u)
    /\ a \notin BlockedAddrs

\* Dial-time guard (ValidateDialAddress): only a parsed, non-blocked address
\* may be dialled directly. NoAddr is the lookup-failure path, handled as a
\* failed request rather than a dial.
DialOK(a) == a \in Addrs /\ a \notin BlockedAddrs

BoundedURLSeqs == UNION {[1..n -> URLs]: n \in 0..MaxHops}
BoundedSeenSeqs == UNION {[1..n -> AllSeen]: n \in 0..MaxHops}

VARIABLES
    stored,        \* URL currently persisted for the source
    phase,         \* where the current fetch attempt is
    src,           \* stored URL snapshotted when the attempt started
    chain,         \* URLs requested so far, in hop order
    seen,          \* address each hop's URL-layer check observed
    directDials,   \* addresses dialled without a proxy
    proxyDials,    \* addresses dialled as the configured proxy endpoint
    saved,         \* URLs accepted by AddSource
    saveSeen       \* address observed by the save-time check, per URL

vars == <<stored, phase, src, chain, seen, directDials, proxyDials, saved,
          saveSeen>>

TypeOK ==
    /\ stored \in URLs
    /\ phase \in Phases
    /\ src \in URLs
    /\ chain \in BoundedURLSeqs
    /\ seen \in BoundedSeenSeqs
    /\ Len(chain) = Len(seen)
    /\ directDials \subseteq Addrs
    /\ proxyDials \subseteq Addrs
    /\ saved \subseteq URLs
    /\ saveSeen \in [URLs -> AllSeen]

Init ==
    /\ stored = PublicLiteralURL
    /\ phase = "ready"
    /\ src = PublicLiteralURL
    /\ chain = <<>>
    /\ seen = <<>>
    /\ directDials = {}
    /\ proxyDials = {}
    /\ saved = {}
    /\ saveSeen = [u \in URLs |-> NoAddr]

\* Save-time validation. A refusal leaves the state unchanged: the source is
\* not persisted, so there is nothing to record.
AddSource(u) ==
    /\ phase = "ready"
    /\ u \in URLs
    /\ \E a \in LookupChoices(u):
         IF SaveOK(u, a)
         THEN /\ stored' = u
              /\ saved' = saved \cup {u}
              /\ saveSeen' = [saveSeen EXCEPT ![u] = a]
              /\ UNCHANGED <<phase, src, chain, seen, directDials, proxyDials>>
         ELSE /\ UNCHANGED vars

\* Direct store write: the database has no destination policy, so this is how
\* a blocked URL enters the store after a valid save.
EditStoredURL(u) ==
    /\ phase = "ready"
    /\ u \in URLs
    /\ stored' = u
    /\ UNCHANGED <<phase, src, chain, seen, directDials, proxyDials, saved,
                  saveSeen>>

\* Fetch-time revalidation of the stored URL, then the first request. A
\* refused URL fails before the fetcher is called.
StartFetch ==
    /\ phase = "ready"
    /\ \E a \in LookupChoices(stored):
         LET ok == FetchOK(stored, a)
         IN /\ src' = stored
            /\ phase' = IF ok THEN "fetching" ELSE "rejected"
            /\ chain' = IF ok THEN <<stored>> ELSE <<>>
            /\ seen' = IF ok THEN <<a>> ELSE <<>>
            /\ UNCHANGED <<stored, directDials, proxyDials, saved, saveSeen>>

\* The guarded dialer on the direct path. net/http resolves the name again
\* here, after the URL-level checks: a public answer earlier and a blocked
\* answer now is the rebinding window the dial guard closes.
DialDirect ==
    /\ phase = "fetching"
    /\ Len(chain) > 0
    /\ \E d \in LookupChoices(chain[Len(chain)]):
         IF d = NoAddr
         THEN \* The name stopped resolving at dial time: no socket exists.
              /\ phase' = "done"
              /\ UNCHANGED <<stored, src, chain, seen, directDials,
                            proxyDials, saved, saveSeen>>
         ELSE IF ~DialOK(d)
         THEN \* ValidateDialAddress refused the concrete address.
              /\ phase' = "rejected"
              /\ UNCHANGED <<stored, src, chain, seen, directDials,
                            proxyDials, saved, saveSeen>>
         ELSE /\ phase' = "awaiting"
              /\ directDials' = directDials \cup {d}
              /\ UNCHANGED <<stored, src, chain, seen, proxyDials, saved,
                            saveSeen>>

\* Trusted-proxy path. The proxy is selected by transport configuration, not
\* by the request URL, so the dialer only ever connects to ProxyAddr and the
\* exception cannot be widened to an arbitrary destination.
DialProxy ==
    /\ phase = "fetching"
    /\ Len(chain) > 0
    /\ phase' = "awaiting"
    /\ proxyDials' = proxyDials \cup {ProxyAddr}
    /\ UNCHANGED <<stored, src, chain, seen, directDials, saved, saveSeen>>

Respond ==
    /\ phase = "awaiting"
    /\ phase' = "done"
    /\ UNCHANGED <<stored, src, chain, seen, directDials, proxyDials, saved,
                  saveSeen>>

\* One redirect hop. The target is validated before it is appended, so it
\* cannot be requested on a later DialDirect/DialProxy step unless it passed
\* RedirectOK. A refused target fails the whole fetch.
RedirectTo(u) ==
    /\ phase = "awaiting"
    /\ u \in URLs
    /\ Len(chain) < MaxHops
    /\ \E a \in LookupChoices(u):
         IF RedirectOK(u, a)
         THEN /\ phase' = "fetching"
              /\ chain' = Append(chain, u)
              /\ seen' = Append(seen, a)
              /\ UNCHANGED <<stored, src, directDials, proxyDials, saved,
                            saveSeen>>
         ELSE /\ phase' = "rejected"
              /\ UNCHANGED <<stored, src, chain, seen, directDials,
                            proxyDials, saved, saveSeen>>

Reset ==
    /\ phase \in {"done", "rejected"}
    /\ phase' = "ready"
    /\ chain' = <<>>
    /\ seen' = <<>>
    /\ UNCHANGED <<stored, src, directDials, proxyDials, saved, saveSeen>>

Next ==
    \/ \E u \in URLs: AddSource(u)
    \/ \E u \in URLs: EditStoredURL(u)
    \/ StartFetch
    \/ DialDirect
    \/ DialProxy
    \/ Respond
    \/ \E u \in URLs: RedirectTo(u)
    \/ Reset

Spec == Init /\ [][Next]_vars

\* The source snapshot still names the first requested hop.
ChainStartsAtSnapshot ==
    Len(chain) = 0 \/ chain[1] = src

\* I17 layer 1: anything the domain validator accepted at save time was a
\* non-blocked destination (or an unreachable name). A refused URL never
\* enters `saved`, so the state does not change.
SavedOnlyAllowed ==
    \A u \in saved: SaveOK(u, saveSeen[u])

\* I17 layer 2: the first request of an attempt carries the snapshot of the
\* store, and it passed fetch-time revalidation at that point in time.
SourceFetchValidated ==
    Len(chain) = 0 \/ FetchOK(chain[1], seen[1])

\* I17 layer 3: every redirect hop was validated with the redirect policy
\* before it was requested. A skipped check is visible as a hop whose
\* recorded observation does not satisfy RedirectOK.
RedirectHopsValidated ==
    \A i \in 2..Len(chain): RedirectOK(chain[i], seen[i])

\* I17 layer 4a: a direct dial never targets a blocked address, even when the
\* dial-time DNS answer differs from the answer the URL check saw.
NoDirectDialToBlocked ==
    directDials \cap BlockedAddrs = {}

\* I17 layer 4b: the trusted-proxy exception never dials an address chosen by
\* the request; it only dials the operator-configured proxy endpoint.
ProxyDialsTrusted ==
    proxyDials \subseteq TrustedProxies

\* Fail closed: a malformed URL was never requested at any layer.
NoMalformedRequested ==
    \A i \in 1..Len(chain): chain[i] \notin MalformedURLs

\* Harm-level property independent of the check predicates: a URL whose only
\* possible answer is a blocked literal was never put on the wire. This
\* catches a validator that was weakened rather than merely left uncalled.
NoBlockedLiteralRequested ==
    \A i \in 1..Len(chain):
        chain[i] \notin {PrivateLiteralURL, TranslationLiteralURL}

\* Fail closed: an unknown/unresolvable redirect target was never requested.
NoUnknownRedirect ==
    \A i \in 2..Len(chain): seen[i] /= NoAddr

\* Fail closed: the dial guard only ever sees a parsed address; NoAddr is the
\* lookup-failure branch, which fails the request without a dial.
DirectDialsParsed ==
    directDials \subseteq Addrs

Inv == TypeOK /\ ChainStartsAtSnapshot /\ SavedOnlyAllowed
       /\ SourceFetchValidated /\ RedirectHopsValidated
       /\ NoDirectDialToBlocked /\ ProxyDialsTrusted /\ DirectDialsParsed
       /\ NoMalformedRequested /\ NoBlockedLiteralRequested
       /\ NoUnknownRedirect

====
