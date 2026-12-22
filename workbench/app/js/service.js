// Calls to a gRPC service of argus over its protobuf contract, as JSON. Zero values are left out of an answer, so read a
// count as `x.count || 0`.
import { baseHeaders, bus } from "./ui.js";
import { currentNamespace } from "./namespace.js";

export const service = name => async (method, body = {}) => {
  let res;
  try {
    res = await fetch(`/${name}/${method}`, { method: "POST", body: JSON.stringify(body),
      headers: { ...baseHeaders(), "content-type": "application/json", "argus-namespace": currentNamespace() } });
  } catch {
    throw new Error("The service did not answer. Check that it is still running.");
  }
  const data = await res.json().catch(() => ({}));
  if (res.status === 401) bus.emit("auth");
  if (!res.ok) throw Object.assign(new Error(data.message || `Request failed (${res.status})`), { code: data.code });
  return data;
};
