export const newID = () => crypto.randomUUID().replaceAll("-", "");

export function pairing(text) {
  const match = /^(\d{1,5})\.([0-9a-f]{64})$/.exec(text.trim());
  if (!match || Number(match[1]) < 1 || Number(match[1]) > 65535)
    throw new Error("PAIRING");
  return { port: Number(match[1]), key: match[2] };
}

async function post(connection, route, body, headers = {}) {
  let response;
  try {
    response = await fetch(`http://127.0.0.1:${connection.port}/v1/${route}`, {
      method: "POST",
      headers: { "Content-Type": "application/json", ...headers },
      body: JSON.stringify(body),
      credentials: "omit",
      redirect: "error",
      cache: "no-store",
      signal: AbortSignal.timeout(25000),
    });
  } catch {
    throw new Error("OFFLINE");
  }
  if (response.status === 403) throw new Error("PAIRING");
  if (!response.ok) throw new Error("UNCONFIRMED");
  return response.json();
}

// Verify the listener before disclosing a pairing key or download URL to this port.
export async function verify(connection) {
  if (!connection) throw new Error("PAIRING");
  const nonce = newID();
  const { proof } = await post(connection, "verify", { nonce });
  const encoder = new TextEncoder();
  const key = await crypto.subtle.importKey(
    "raw",
    encoder.encode(connection.key),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["verify"],
  );
  if (!/^[0-9a-f]{64}$/.test(proof)) throw new Error("PAIRING");
  const bytes = Uint8Array.from(proof.match(/../g), (value) =>
    parseInt(value, 16),
  );
  if (!(await crypto.subtle.verify("HMAC", key, bytes, encoder.encode(nonce))))
    throw new Error("PAIRING");
}

export async function submit(connection, row, headers) {
  return post(
    connection,
    "link",
    {
      id: row.id,
      url: row.url,
      referer: row.referer,
      headers,
      headerOrigin: row.headerOrigin,
    },
    { Authorization: "Bearer " + connection.key },
  );
}
