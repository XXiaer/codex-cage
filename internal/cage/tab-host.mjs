#!/usr/bin/node
// Firefox native messaging uses length-prefixed UTF-8 on stdin/stdout.
// The private, per-display socket carries one JSON message per line.
import { connect } from "node:net";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { endianness } from "node:os";

const socket = connect(join(process.env.XDG_RUNTIME_DIR, "extension.sock"));
socket.on("error", () => process.exit(1));
socket.on("close", () => process.exit(0));
process.stdin.on("end", () => socket.end());
const order = endianness();
createInterface({ input: socket }).on("line", line => {
  const bytes = Buffer.from(line);
  const header = Buffer.alloc(4);
  header["writeUInt32" + order](bytes.length);
  process.stdout.write(Buffer.concat([header, bytes]));
});
let buffer = Buffer.alloc(0);
process.stdin.on("data", chunk => {
  buffer = Buffer.concat([buffer, chunk]);
  while (buffer.length >= 4) {
    const size = buffer["readUInt32" + order](0);
    if (size > 4 * 1024 * 1024) process.exit(1);
    if (buffer.length < size + 4) break;
    socket.write(buffer.subarray(4, 4 + size));
    socket.write("\n");
    buffer = buffer.subarray(4 + size);
  }
});
