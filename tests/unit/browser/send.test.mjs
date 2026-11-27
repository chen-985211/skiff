import test from "node:test";
import assert from "node:assert/strict";
import { sendRows } from "../../../extensions/chromium/batch.mjs";

test("only confirmed links turn green and retries send only failed URLs", async () => {
  const rows = ["a", "a", "b", "c"].map((url, i) => ({
    id: String(i),
    url,
    status: "pending",
  }));
  const calls = [];
  const submit = async (row) => {
    calls.push(row.url);
    return {
      id: row.id,
      status:
        row.url === "b" ? "duplicate" : row.url === "c" ? "failed" : "added",
      code: "TEST",
    };
  };
  await sendRows(rows, submit, () => {});
  assert.deepEqual(
    rows.map((r) => r.status),
    ["added", "duplicate", "duplicate", "failed"],
  );
  rows[3].status = "pending";
  await sendRows(
    rows,
    async (r) => {
      calls.push(r.url);
      return { id: r.id, status: "added" };
    },
    () => {},
  );
  assert.deepEqual(calls.sort(), ["a", "b", "c", "c"]);
  assert.equal(rows[3].status, "added");
});

test("missing or mismatched acknowledgment stays retryable", async () => {
  for (const receipt of [
    {},
    { id: "other", status: "added" },
    { id: "item", status: "whatever" },
  ]) {
    const rows = [{ id: "item", url: "a", status: "pending" }];
    await sendRows(
      rows,
      async () => receipt,
      () => {},
    );
    assert.equal(rows[0].status, "failed");
  }
});
