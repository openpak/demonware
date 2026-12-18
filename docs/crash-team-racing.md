# Crash Team Racing Nitro-Fueled: from feasibility study to server

> **Current Switch client: Harbor**, at
> `~/REPOS/Openpak/emulators/harbor`. Harbor is an independent
> OpenPak project based on Eden. Citron, Ryujinx (desktop and Android), and
> the former OpenPak Eden checkouts have been removed. References to those
> forks below record historical evidence only: do not run their commands,
> reinstall them, or select them for current work. Use Harbor's README and
> current handoff for builds and testing; old results do not establish Harbor parity.

This carries forward `platforms/switch/games/crash-team-racing` (a documentation-only feasibility study,
2026-09-09 to 2026-09-15), which this repository supersedes. The study's verdict and the
answers to its unknowns are kept here; its experiment list is kept only where it still
applies.

## What the study established (still true)

- CTR:NF on Switch is a **Demonware** title, not NEX, NPLN or BAAS: it logs in to
  `lavender-switch-auth3.prod.demonware.net` and then `lavender-switch-lobby.prod.demonware.net`,
  seen live in OpenPak's own citron tree (`emulators/citron/src/core/hle/service/sockets/
  sfdnsres.cpp` and `bsd.cpp`, the exact-host redirect and its port-443 companion).
- Its symbols include `igNetTaskLsgGetTicket` and `igNetTaskLsgAuthenticateTicket`: auth3 then
  the Lobby Service Gateway, the BitDemon family's own names.
- Racing is peer to peer: there is no server simulation to rebuild. The server's job is
  identity, matchmaking, and the economy around the races.
- Nintendo supplies only identity (the NSA id_token), which is what auth3 receives.

## The study's unknowns, answered

| Unknown | Answer (source in `protocol.md` section 10) |
| --- | --- |
| U1 what is inside the TLS | auth3 is HTTPS with a JSON body; the lobby is *not* TLS: a raw TCP stream (hello, then length-prefixed frames, then an AES/HMAC channel keyed by the ticket). `docs/protocol.md` §2-3. |
| U2 what auth3 wants | The NSA id_token inside `extra_data`; the reply is a 128-byte ticket readable in the clear (magic `DE AD BD EF`). No key baked into the client is needed for the lobby. CTR additionally checks an `X-Signature` on the reply, which passes once the client carries OpenPak's key (`tools/ctr-key-patch`). |
| U3 the matchmaking protocol | Async matchmaking, service 145, with JSON search/host/backend documents and pushes 2001/2005/2006/2008; friend sessions on service 138/14. `docs/protocol.md` §8. |
| U4 does the client hard-fail before the network | No, but it hard-fails on an unsigned auth reply (the `X-Signature` check). That is a client-side gate: a server cannot pass it alone. |
| U5 hardware parity | Still open. A console needs the Demonware names in DNS (nn-sssl-dns), the OpenPak CA trusted for the auth3 certificate, and the signature mod. |

## What remains of the study's plan

- **E1 (does real Demonware accept an OpenPak console?)** was never run and no longer gates
  anything: the server exists. It still matters for one decision: if the real service accepts
  OpenPak consoles, redirecting `lavender-*` to this server is optional for CTR.
- **E6 (hardware)** is the next real test, and it needs the CTR key patch (shipped by `openpak.nro` and built into the emulators).
- **Non-goals of the study** (leaderboard parity, Grand Prix live content, anti-cheat,
  telemetry) stand. The Pit Stop economy, listed there as a non-goal, is implemented because
  the game's own data made it cheap and the shop is unusable without balances.

## Open

- The lobby port: the citron hook rewrites port 443 for the lobby host as well as auth3, but
  the lobby is plain TCP and the fact source serves it on 3074. See `protocol.md` section 10.
- The `X-Signature` key: solved by [`tools/ctr-key-patch`](../tools/ctr-key-patch), a
  data-only swap of the embedded modulus, found and verified in OpenPak's own dump of the final
  update. Not yet run.
- **Rewards Shop inventory (opt-in):** setting `DEMONWARE_CTR_REWARDS=1` with `DEMONWARE_CTR_REWARDS_URL` and `DEMONWARE_CTR_REWARDS_KEY[_FILE]` (or `REWARDS_EVENTS_*`) merges owned `game=crash-team-racing` Rewards cosmetics into `getInventoryPaginated` (task 165) and excludes them from local Wumpa Coin pricing in `purchaseSkus` (task 154). `game_ref` values are decimal CTR catalog item IDs (or `sku:<id>` to expand a SKU from `skus.tsv`); [`tools/gen_ctr_rewards.py`](../tools/gen_ctr_rewards.py) converts a local `skus.tsv` into a Rewards import JSON. Wumpa Coins and client-reported race events (service 125) remain strictly local and never mint Rewards points.
