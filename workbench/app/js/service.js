// Calls to a service of argus over its protobuf contract, as JSON. Every field has the name it has in proto/, also when
// it is zero. One that is optional is left out when it is not set.
import { api, timeView, PAST } from "./ui.js"

// The calls that change something. A preview of a change does not.
const WRITES = /^(Accept|AskFor|Bulk|Cancel|Change|Correct|Create|Decide|Delete|Edit|Import|Pin|Place|Put|Read|Refresh|Set|Start|Take|Undo|Unpin|Update)/

// The calls of a service. With `past` its reads answer for the point in time that the screens look at.
export const service = (name, { past } = {}) => async (method, body = {}) => {
  const reads = !WRITES.test(method) || !!body.preview || !!body.dry_run, t = timeView.get()
  if (!reads && timeView.active()) throw new Error(PAST)
  const headers = past && { ...t.valid_at && { "x-valid-at": t.valid_at }, ...t.tx_at && { "x-tx-at": t.tx_at } }
  return api(`/${name}/${method}`, { method: "POST", body, reads, headers })
}
