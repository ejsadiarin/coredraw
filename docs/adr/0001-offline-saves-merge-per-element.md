# Offline saves merge per element; the web picks board ids

The web now sends every write through an Outbox queue on the device and resends until coredraw confirms it ([coregateway ADR-0009](https://github.com/ejsadiarin/coregateway/blob/main/docs/adr/0009-offline-writes-go-through-an-outbox-queue.md)). A board is saved whole, guarded by its revision: a save with a revision coredraw has moved past is **409**. A drawing made offline will often be behind.

1. **Creating a board takes the web's id.** Not a UUID, or the nil UUID, is **400**; an id the owner already holds returns that board (**200**); an id another owner holds is a plain **409**.
2. **A refused save is merged, in the web, and saved again.** On 409 the web fetches the board, merges the two scenes element by element with Excalidraw's own reconcile (each element's `version`, then `versionNonce`), and saves the merge against the fetched revision. Shapes drawn on either device survive; a shape changed on both keeps the later version. The revision guard stays as it is, so coredraw needs no scene logic.
3. **Title and doc are fields with edit times.** A board's title and its markdown doc each keep an edit time, and a save applies each only when its edit time is newer, capped at coredraw's now. A deleted board wins: a save to it is **404**, shown as deleted on another device.

**Considered options**: last save wins for the whole scene (rejected: an offline sketch on the phone would wipe the laptop's drawing); merging scenes in coredraw (rejected: coredraw would have to understand Excalidraw's element format, which the web already ships).

**Consequences**: one migration adds edit times for title and doc. Deleted elements must stay in the scene as Excalidraw's tombstones (`isDeleted`) for the merge to see them; the web's `sceneToSnapshot` drops them today, and keeps them from now on. They are small, but a board edited for years grows; pruning old ones is left for when it matters.
