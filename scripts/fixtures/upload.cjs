// Exercise the same upload protocol as the web client on a disposable instance.
const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");

const digest = (data) => createHash("sha256").update(data).digest("hex");

exports.upload = async (client, base, data) => {
  const bytes = Buffer.from(data);
  const sizeBytes = String(bytes.length);
  let part = await client(base, "POST", { sizeBytes, sha256: digest(bytes) });
  const { id, chunkBytes } = part;
  assert.ok(id && chunkBytes > 0);
  while (!part.ready) {
    const offset = Number(part.receivedBytes);
    assert.ok(Number.isSafeInteger(offset) && offset >= 0 && offset < bytes.length);
    const block = bytes.subarray(offset, offset + chunkBytes);
    part = await client(base + "/" + id + "/parts/" + offset + "/" + digest(block), "PUT", block);
    assert.equal(part.id, id);
    assert.equal(part.receivedBytes, String(offset + block.length));
  }
  assert.equal(part.receivedBytes, sizeBytes);
  return id;
};
