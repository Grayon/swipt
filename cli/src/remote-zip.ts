import fs from "node:fs";
import path from "node:path";
import { crc32, inflateRawSync } from "node:zlib";

interface Entry {
  name: string;
  method: number;
  crc: number;
  compressedSize: number;
  size: number;
  mode: number;
  offset: number;
  end: number;
}

export interface RemoteZip {
  size: number;
  read: (
    start: number,
    end: number,
    received: (bytes: number) => void,
  ) => Promise<Uint8Array>;
}

const rangeGap = 1 << 20;

const view = (data: Uint8Array) =>
  new DataView(data.buffer, data.byteOffset, data.byteLength);

async function entries({ size, read }: RemoteZip) {
  const tailStart = Math.max(0, size - 22 - 0xffff);
  const tail = await read(tailStart, size, () => {});
  const tailView = view(tail);
  let record = tail.length - 22;
  while (record >= 0 && tailView.getUint32(record, true) !== 0x06054b50) {
    record--;
  }
  if (record < 0) {
    throw new Error("the archive has no end of central directory record");
  }
  const count = tailView.getUint16(record + 10, true);
  const directorySize = tailView.getUint32(record + 12, true);
  const directoryOffset = tailView.getUint32(record + 16, true);
  if (directoryOffset === 0xffffffff) {
    throw new Error("ZIP64 archives are not supported");
  }
  const directory =
    directoryOffset >= tailStart
      ? tail.subarray(
          directoryOffset - tailStart,
          directoryOffset - tailStart + directorySize,
        )
      : await read(directoryOffset, directoryOffset + directorySize, () => {});
  const data = view(directory);
  const decoder = new TextDecoder();
  const result: Entry[] = [];
  let position = 0;
  for (let index = 0; index < count; index++) {
    if (data.getUint32(position, true) !== 0x02014b50) {
      throw new Error("the archive has a malformed central directory");
    }
    const nameLength = data.getUint16(position + 28, true);
    result.push({
      name: decoder.decode(
        directory.subarray(position + 46, position + 46 + nameLength),
      ),
      method: data.getUint16(position + 10, true),
      crc: data.getUint32(position + 16, true),
      compressedSize: data.getUint32(position + 20, true),
      size: data.getUint32(position + 24, true),
      mode: data.getUint32(position + 38, true) >>> 16,
      offset: data.getUint32(position + 42, true),
      end: directoryOffset,
    });
    position +=
      46 +
      nameLength +
      data.getUint16(position + 30, true) +
      data.getUint16(position + 32, true);
  }
  const ordered = result.toSorted((a, b) => a.offset - b.offset);
  for (let index = 0; index < ordered.length - 1; index++) {
    ordered[index].end = ordered[index + 1].offset;
  }
  return result;
}

function content(entry: Entry, data: Uint8Array) {
  const header = view(data);
  if (header.getUint32(0, true) !== 0x04034b50) {
    throw new Error(`${entry.name} has a malformed local header`);
  }
  const start = 30 + header.getUint16(26, true) + header.getUint16(28, true);
  const compressed = data.subarray(start, start + entry.compressedSize);
  let result: Uint8Array;
  switch (entry.method) {
    case 0:
      result = compressed;
      break;
    case 8:
      result = inflateRawSync(compressed);
      break;
    default:
      throw new Error(
        `${entry.name} uses unsupported compression method ${entry.method}`,
      );
  }
  if (result.length !== entry.size || crc32(result) !== entry.crc) {
    throw new Error(`${entry.name} is corrupt`);
  }
  return result;
}

const sameContent = (file: string, entry: Entry) => {
  const stat = fs.statSync(file, { throwIfNoEntry: false });
  return (
    stat !== undefined &&
    stat.isFile() &&
    stat.size === entry.size &&
    crc32(fs.readFileSync(file)) === entry.crc
  );
};

export async function extractRemoteZip(
  zip: RemoteZip,
  directory: string,
  local: (name: string) => string[],
  progress: (received: number, total: number) => void,
) {
  const missing: Entry[] = [];
  for (const entry of await entries(zip)) {
    const file = path.join(directory, entry.name);
    if (entry.name.endsWith("/")) {
      fs.mkdirSync(file, { recursive: true });
      continue;
    }
    fs.mkdirSync(path.dirname(file), { recursive: true });
    const source = local(entry.name).find((it) => sameContent(it, entry));
    if (source === undefined) {
      missing.push(entry);
      continue;
    }
    fs.copyFileSync(source, file, fs.constants.COPYFILE_FICLONE);
    fs.chmodSync(file, entry.mode & 0o777);
  }
  const ranges: Entry[][] = [];
  for (const entry of missing.toSorted((a, b) => a.offset - b.offset)) {
    const last = ranges.at(-1);
    if (last !== undefined && entry.offset - last.at(-1)!.end <= rangeGap) {
      last.push(entry);
    } else {
      ranges.push([entry]);
    }
  }
  const total = ranges.reduce(
    (sum, range) => sum + range.at(-1)!.end - range[0].offset,
    0,
  );
  let received = 0;
  progress(received, total);
  for (const range of ranges) {
    const start = range[0].offset;
    const data = await zip.read(start, range.at(-1)!.end, (bytes) => {
      received += bytes;
      progress(received, total);
    });
    for (const entry of range) {
      const file = path.join(directory, entry.name);
      fs.writeFileSync(
        file,
        content(entry, data.subarray(entry.offset - start, entry.end - start)),
      );
      fs.chmodSync(file, entry.mode & 0o777);
    }
  }
}
