// A group may share one desktop receipt when the same link occurs twice in a batch.
export async function sendRows(rows, submit, changed) {
  const confirmed = new Set(
    rows
      .filter((row) => ["added", "duplicate"].includes(row.status))
      .map((row) => row.url),
  );
  const groups = new Map();
  for (const row of rows.filter((row) => row.status === "pending")) {
    if (!groups.has(row.url)) groups.set(row.url, []);
    groups.get(row.url).push(row);
  }
  const jobs = groups.values();
  async function worker() {
    for (const group of jobs) {
      const first = group[0];
      let status = "duplicate",
        code = "";
      if (!confirmed.has(first.url)) {
        try {
          const receipt = await submit(first);
          if (
            receipt?.id !== first.id ||
            !["added", "duplicate", "failed"].includes(receipt.status)
          ) {
            throw new Error("UNCONFIRMED");
          }
          status = receipt.status;
          code = receipt.code || "";
        } catch (error) {
          status = "failed";
          code = error.message || "UNCONFIRMED";
        }
      }
      for (const row of group) {
        row.status =
          row === first || status === "failed" ? status : "duplicate";
        row.code = code;
      }
      changed();
    }
  }
  await Promise.all(Array.from({ length: Math.min(4, groups.size) }, worker));
}
