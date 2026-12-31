// Reads Word documents (.docx) in the browser: a zip file with XML and pictures.
// Loaded by app.js on the first one only.

const maxDocxBytes = 50 * 1024 * 1024; // as for PDFs
const maxPartBytes = 60 * 1024 * 1024; // unpacked, as a small zip can hold a huge file
const maxTextChars = 60000; // about 20,000 tokens, which go to the model again every turn
const maxImages = 10; // up to about 2,000 tokens each
// Smaller pictures are icons, bullets and lines.
const minImagePixels = 32;
const minImageEmu = 216000; // 6 mm as shown on the page

// Stand for picture n in the text until it is known which ones are sent.
const imageMark = (n) => `\uE000${n}\uE001`;
const imageMarks = /\uE000(\d+)\uE001/g;
const clean = (s) => s.replace(/[\uE000\uE001]/g, "");

const imageTypes = { jpg: "image/jpeg", jpeg: "image/jpeg", png: "image/png", gif: "image/gif", bmp: "image/bmp", webp: "image/webp", tif: "image/tiff", tiff: "image/tiff" };
// Tick boxes and arrows from the Wingdings font.
const symbols = { F0FE: "☑", F0FD: "☒", F0FC: "✓", F0A8: "☐", F06F: "☐", F0E0: "→" };

const damaged = () => new Error("this file is damaged or not a Word document");

// --- Zip ---

const view = async (blob) => new DataView(await blob.arrayBuffer());

// Lists the files in the zip: name -> {start, method, packed, key}.
async function openZip(file) {
  const tailStart = Math.max(0, file.size - 65557); // the end record and the longest comment
  const tail = await view(file.slice(tailStart));
  let end = tail.byteLength - 22;
  while (end >= 0 && tail.getUint32(end, true) !== 0x06054b50) end--;
  if (end < 0) {
    const head = await view(file.slice(0, 4));
    if (head.byteLength === 4 && head.getUint32(0) === 0xd0cf11e0) {
      throw new Error("this document has a password or is in the old Word format; save it as .docx without a password and attach that");
    }
    throw damaged();
  }
  const dirStart = tail.getUint32(end + 16, true);
  const dir = await view(file.slice(dirStart, dirStart + tail.getUint32(end + 12, true)));
  const entries = new Map();
  for (let at = 0; at + 46 <= dir.byteLength && dir.getUint32(at, true) === 0x02014b50; ) {
    const nameLength = dir.getUint16(at + 28, true);
    const name = new TextDecoder().decode(new Uint8Array(dir.buffer, at + 46, nameLength));
    entries.set(name, {
      method: dir.getUint16(at + 10, true),
      packed: dir.getUint32(at + 20, true),
      start: dir.getUint32(at + 42, true),
      key: `${dir.getUint32(at + 16, true)}:${dir.getUint32(at + 24, true)}`, // checksum and size: the same for copies
    });
    at += 46 + nameLength + dir.getUint16(at + 30, true) + dir.getUint16(at + 32, true);
  }
  return entries;
}

// Unpacks one file of the zip.
async function unzip(file, { start, method, packed }) {
  const header = await view(file.slice(start, start + 30));
  if (header.byteLength < 30) throw damaged();
  const from = start + 30 + header.getUint16(26, true) + header.getUint16(28, true);
  const data = file.slice(from, from + packed);
  if (method === 0) return new Uint8Array(await data.arrayBuffer());
  if (method !== 8) throw damaged();
  let stream;
  try {
    stream = new DecompressionStream("deflate-raw");
  } catch {
    throw new Error("this browser is too old to open Word documents");
  }
  const reader = data.stream().pipeThrough(stream).getReader();
  const chunks = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read().catch(() => { throw damaged(); });
    if (done) break;
    size += value.length;
    if (size > maxPartBytes) {
      reader.cancel();
      throw new Error("too large when unpacked");
    }
    chunks.push(value);
  }
  return new Uint8Array(await new Blob(chunks).arrayBuffer());
}

// --- XML ---
// Elements are found by local name, as there are two sets of namespaces (ISO
// "strict" documents have their own).

const kids = (el, name) => (el ? [...el.children].filter((c) => c.localName === name) : []);
const kid = (el, ...path) => path.reduce((at, name) => kids(at, name)[0], el);
const attr = (el, name) => (el ? [...el.attributes].find((a) => a.localName === name)?.value : undefined);
const val = (el, ...path) => attr(kid(el, ...path), "val");
const num = (s) => (s === undefined ? undefined : Number(s));
const isOn = (el) => !!el && !["0", "false", "off"].includes(attr(el, "val"));
// Refers to a relationship, unlike other attributes that are called id.
const relAttr = (el, name) => [...el.attributes].find((a) => a.localName === name && /relationships$/.test(a.namespaceURI))?.value;

function resolvePath(base, target) {
  const parts = target.startsWith("/") ? [] : base.split("/").slice(0, -1);
  for (const p of target.split("/")) {
    if (p === "..") parts.pop();
    else if (p && p !== ".") parts.push(p);
  }
  return parts.join("/");
}

// Returns a function that reads a part of the document: its XML and what it links to.
async function openParts(file) {
  const zip = await openZip(file);
  const xml = async (path) => {
    if (!zip.has(path)) return null;
    const bytes = await unzip(file, zip.get(path));
    const utf16 = bytes[0] === 0xff && bytes[1] === 0xfe;
    const doc = new DOMParser().parseFromString(new TextDecoder(utf16 ? "utf-16le" : "utf-8").decode(bytes), "application/xml");
    if (doc.getElementsByTagName("parsererror").length) throw damaged();
    return doc.documentElement;
  };
  const part = async (path) => {
    const root = path === "" ? null : await xml(path);
    const rels = new Map();
    for (const r of kids(await xml(path.replace(/[^/]*$/, (name) => `_rels/${name}.rels`)), "Relationship")) {
      const external = attr(r, "TargetMode") === "External";
      const target = attr(r, "Target") || "";
      rels.set(attr(r, "Id"), { type: (attr(r, "Type") || "").split("/").pop(), external, target: external ? target : resolvePath(path, target) });
    }
    return { root, rels };
  };
  return { zip, part };
}

// --- Styles and list numbers ---

function readStyles(root) {
  const styles = new Map();
  for (const s of kids(root, "style")) styles.set(attr(s, "styleId"), s);
  // Looks in a style and those it is based on.
  return (id, find) => {
    for (let depth = 0; id !== undefined && depth < 20; depth++) {
      const style = styles.get(id);
      const found = style && find(style);
      if (found !== undefined) return found;
      id = val(style, "basedOn");
    }
    return undefined;
  };
}

function toLetters(n) {
  return n < 1 ? String(n) : String.fromCharCode(97 + ((n - 1) % 26)).repeat(Math.ceil(n / 26));
}

function toRoman(n) {
  let out = "";
  for (const [value, letters] of [[1000, "m"], [900, "cm"], [500, "d"], [400, "cd"], [100, "c"], [90, "xc"], [50, "l"], [40, "xl"], [10, "x"], [9, "ix"], [5, "v"], [4, "iv"], [1, "i"]]) {
    for (; n >= value; n -= value) out += letters;
  }
  return out;
}

const numberFormats = {
  lowerLetter: toLetters,
  upperLetter: (n) => toLetters(n).toUpperCase(),
  lowerRoman: toRoman,
  upperRoman: (n) => toRoman(n).toUpperCase(),
  decimalZero: (n) => String(n).padStart(2, "0"),
};

// Word stores no list numbers, only how to count, so this counts along. Contracts
// refer to them ("see article 3.2").
function readNumbering(root, fromStyle) {
  const abstracts = new Map(kids(root, "abstractNum").map((a) => [attr(a, "abstractNumId"), a]));
  const nums = new Map(kids(root, "num").map((n) => [attr(n, "numId"), n]));
  const counters = new Map(); // by abstractNum, which several lists can share
  const started = new Set();

  const find = (numId, depth = 0) => {
    const list = nums.get(numId);
    const id = val(list, "abstractNumId");
    const abstract = abstracts.get(id);
    const link = val(abstract, "numStyleLink");
    const linked = link !== undefined && depth < 5 && fromStyle(link, (s) => val(s, "pPr", "numPr", "numId"));
    return linked ? find(linked, depth + 1) : { list, id, abstract };
  };
  const at = (elements, ilvl) => elements.find((l) => Number(attr(l, "ilvl")) === ilvl);

  return {
    levelOfStyle(numId, styleId) {
      return num(attr(kids(find(numId).abstract, "lvl").find((l) => val(l, "pStyle") === styleId), "ilvl"));
    },
    // The number or bullet of the next paragraph in a list.
    next(numId, ilvl) {
      const { list, id, abstract } = find(numId);
      if (!abstract) return "";
      const overrides = kids(list, "lvlOverride");
      const level = (n) => kid(at(overrides, n), "lvl") || at(kids(abstract, "lvl"), n);
      const start = (n) => num(val(at(overrides, n), "startOverride")) ?? num(val(level(n), "start")) ?? 0;
      if (!counters.has(id)) counters.set(id, []);
      const counts = counters.get(id);
      if (!started.has(numId)) {
        started.add(numId);
        for (const o of overrides) if (kid(o, "startOverride")) delete counts[Number(attr(o, "ilvl"))];
      }
      for (let n = 0; n < ilvl; n++) counts[n] ??= start(n);
      counts[ilvl] = counts[ilvl] === undefined ? start(ilvl) : counts[ilvl] + 1;
      counts.length = ilvl + 1;

      const format = val(level(ilvl), "numFmt");
      if (format === "bullet") return "-";
      const legal = isOn(kid(level(ilvl), "isLgl"));
      return (val(level(ilvl), "lvlText") || "").replace(/%(\d)/g, (_, d) => {
        const n = d - 1;
        const f = val(level(n), "numFmt");
        return f === "none" || counts[n] === undefined ? "" : ((!legal && numberFormats[f]) || String)(counts[n]);
      }).trim();
    },
  };
}

// --- Text ---

const joinBlocks = (blocks) =>
  blocks.reduce((out, b, i) => out + (i === 0 ? "" : b.list && blocks[i - 1].list ? "\n" : "\n\n") + b.text, "");

// Returns the text of a document with marks for its pictures, and those pictures.
async function readText({ zip, part }) {
  const top = await part("");
  const mainPath = [...top.rels.values()].find((r) => r.type === "officeDocument")?.target ?? "word/document.xml";
  const main = await part(mainPath);
  if (kid(main.root, "body") === undefined) throw damaged();
  const related = async (type) => {
    const rel = [...main.rels.values()].find((r) => r.type === type && !r.external);
    return rel ? part(rel.target) : { root: null, rels: new Map() };
  };
  const fromStyle = readStyles((await related("styles")).root);
  const numbering = readNumbering((await related("numbering")).root, fromStyle);

  const images = []; // {path, key, alt, small}; without a path it can't be read
  const notes = []; // {kind, id} of footnotes, endnotes and comments, in order
  let rels = main.rels; // of the part being read
  let drawing = {}; // the drawing around a picture

  const addImage = (path) => {
    const { alt, small } = drawing;
    images.push({ path, key: zip.get(path)?.key, alt, small });
    return imageMark(images.length - 1);
  };
  const addPicture = (id) => {
    const rel = rels.get(id);
    return addImage(rel && !rel.external && zip.has(rel.target) ? rel.target : undefined);
  };
  const addNote = (kind, el) => {
    notes.push({ kind, id: attr(el, "id") });
    return `[${kind} ${notes.filter((n) => n.kind === kind).length}]`;
  };

  const inline = (el) => (el ? [...el.children].map(inlineElement).join("") : "");

  const math = {
    f: (el) => `(${inline(kid(el, "num"))})/(${inline(kid(el, "den"))})`,
    sSup: (el) => `${inline(kid(el, "e"))}^(${inline(kid(el, "sup"))})`,
    sSub: (el) => `${inline(kid(el, "e"))}_(${inline(kid(el, "sub"))})`,
    rad: (el) => `root${inline(kid(el, "deg"))}(${inline(kid(el, "e"))})`,
  };

  function inlineElement(el) {
    const name = el.localName;
    if (/\/math$/.test(el.namespaceURI) && math[name]) return math[name](el);
    switch (name) {
      case "pPr": case "rPr": case "del": case "moveFrom": // the last two: removed with Track Changes on
        return "";
      case "r":
        return isOn(kid(el, "rPr", "vanish")) ? "" : inline(el); // hidden text
      case "t":
        return clean(el.textContent);
      case "tab": case "ptab":
        return "\t";
      case "br": case "cr":
        return "\n";
      case "noBreakHyphen":
        return "-";
      case "sym":
        return symbols[(attr(el, "char") || "").toUpperCase()] || "";
      case "fldChar": {
        const box = kid(el, "ffData", "checkBox");
        return box ? (isOn(kid(box, "checked") || kid(box, "default")) ? "☑" : "☐") : "";
      }
      case "AlternateContent": // the same thing for newer and for older programs
        for (const c of el.children) {
          const text = inline(c);
          if (text.trim()) return text;
        }
        return "";
      case "hyperlink": {
        const text = inline(el);
        const link = rels.get(relAttr(el, "id"));
        return link?.external && text.trim() && !link.target.includes(text.trim()) ? `[${text}](${clean(link.target)})` : text;
      }
      case "drawing": case "pict": case "object": {
        const outer = drawing;
        const frame = kid(el, "inline") || kid(el, "anchor");
        const alt = attr(kid(frame, "docPr"), "descr") || "";
        const size = kid(frame, "extent");
        drawing = { alt: clean(alt).replace(/\s+/g, " ").trim().slice(0, 200), small: Math.min(num(attr(size, "cx")) ?? Infinity, num(attr(size, "cy")) ?? Infinity) < minImageEmu };
        const text = inline(el);
        drawing = outer;
        return text;
      }
      case "blip": {
        const id = relAttr(el, "embed") || relAttr(el, "link");
        return id ? addPicture(id) : "";
      }
      case "imagedata": {
        const id = relAttr(el, "id");
        return id ? addPicture(id) : "";
      }
      case "chart": case "relIds": // a chart, or a SmartArt diagram
        return addImage(undefined);
      case "txbxContent":
        return `\n${joinBlocks(blocks(el))}\n`;
      case "footnoteReference":
        return addNote("footnote", el);
      case "endnoteReference":
        return addNote("endnote", el);
      case "commentReference":
        return addNote("comment", el);
      default:
        return inline(el);
    }
  }

  function paragraph(p) {
    const pPr = kid(p, "pPr");
    const style = val(pPr, "pStyle");
    const numId = val(pPr, "numPr", "numId") ?? fromStyle(style, (s) => val(s, "pPr", "numPr", "numId"));
    let label = "";
    let ilvl = 0;
    if (numId !== undefined && numId !== "0") {
      ilvl = num(val(pPr, "numPr", "ilvl")) ?? fromStyle(style, (s) => num(val(s, "pPr", "numPr", "ilvl"))) ?? numbering.levelOfStyle(numId, style) ?? 0;
      label = numbering.next(numId, ilvl); // also for an empty paragraph: Word counts it
    }
    const text = inline(p).trim();
    if (!text) return [];
    // Style names are always in English in the file, unlike their ids.
    const outline = num(val(pPr, "outlineLvl")) ?? fromStyle(style, (s) => {
      const heading = /^(?:heading (\d)|title)$/i.exec(val(s, "name") || "");
      return num(val(s, "pPr", "outlineLvl")) ?? (heading ? (heading[1] || 1) - 1 : undefined);
    });
    if (outline < 9) return [{ text: ["#".repeat(outline + 1), label === "-" ? "" : label, text].filter(Boolean).join(" ") }];
    return [label ? { text: `${"  ".repeat(ilvl)}${label} ${text}`, list: true } : { text }];
  }

  // Rows and cells can be wrapped, for example in a form field.
  const unwrap = (el, name) =>
    [...el.children].flatMap((c) => (c.localName === name ? [c] : ["sdt", "sdtContent", "customXml", "ins"].includes(c.localName) ? unwrap(c, name) : []));

  function table(tbl) {
    const rows = unwrap(tbl, "tr")
      .filter((tr) => !kid(tr, "trPr", "del"))
      .map((tr) => unwrap(tr, "tc").map((tc) => ({ blocks: blocks(tc), span: Math.min(num(val(tc, "tcPr", "gridSpan")) || 1, 63) })));
    // One column: a frame around ordinary text.
    if (rows.every((cells) => cells.length <= 1)) return rows.flat().flatMap((c) => c.blocks);
    const lines = rows.map((cells) => cells.flatMap((c) => [
      joinBlocks(c.blocks).replace(/\s*\n\s*/g, " / ").replace(/\|/g, "\\|"),
      ...Array(c.span - 1).fill(""),
    ]));
    if (!lines.flat().some(Boolean)) return [];
    const text = lines.map((cells) => `| ${cells.join(" | ")} |`);
    text.splice(1, 0, `|${" --- |".repeat(lines[0].length)}`);
    return [{ text: text.join("\n") }];
  }

  function blocks(el) {
    return [...el.children].flatMap((c) => {
      switch (c.localName) {
        case "p": return paragraph(c);
        case "tbl": return table(c);
        case "del": case "moveFrom": return [];
        default: return blocks(c);
      }
    });
  }

  const body = blocks(kid(main.root, "body"));

  // Letters often have the sender here. Pictures in them are logos.
  const margins = new Set();
  for (const type of ["header", "footer"]) {
    for (const el of main.root.getElementsByTagNameNS("*", `${type}Reference`)) {
      const rel = main.rels.get(relAttr(el, "id"));
      if (!rel || rel.external) continue;
      const { root, rels: own } = await part(rel.target);
      if (!root) continue;
      rels = own;
      const count = images.length;
      const text = joinBlocks(blocks(root)).replace(imageMarks, "").trim().replace(/\s*\n\s*/g, " / ");
      images.length = count;
      if (/[\p{L}]/u.test(text)) margins.add(`(Page ${type}: ${text})`);
    }
  }

  const parts = { footnote: await related("footnotes"), endnote: await related("endnotes"), comment: await related("comments") };
  const seen = {};
  const noteLines = [];
  for (const { kind, id } of [...notes]) {
    seen[kind] = (seen[kind] || 0) + 1;
    const el = kids(parts[kind].root, kind).find((n) => attr(n, "id") === id);
    if (!el) continue;
    rels = parts[kind].rels;
    const author = kind === "comment" && attr(el, "author");
    noteLines.push({ text: `[${kind} ${seen[kind]}]${author ? ` ${clean(author)}:` : ""} ${joinBlocks(blocks(el))}`, list: true });
  }
  return { text: joinBlocks([...[...margins].map((text) => ({ text })), ...body, ...noteLines]), images };
}

// --- Pictures ---

// Returns the picture as a file, "small" when it is too small to matter, or null
// when the browser can't open it, such as the old Windows formats EMF and WMF.
async function openImage(file, zip, path) {
  const type = imageTypes[path.split(".").pop().toLowerCase()];
  if (!type) return null;
  let bitmap;
  try {
    const blob = new Blob([await unzip(file, zip.get(path))], { type });
    bitmap = await createImageBitmap(blob);
    return Math.min(bitmap.width, bitmap.height) < minImagePixels ? "small" : blob;
  } catch {
    return null;
  } finally {
    bitmap?.close();
  }
}

// Returns the files to send for a Word document: its text, and its pictures, which
// the text refers to by number. notice tells the user what was left out, if anything;
// the model reads the same in the text. Returns null once cancelled() is true.
export async function readDocx(file, { cancelled }) {
  if (file.size > maxDocxBytes) throw new Error("larger than 50 MB");
  const parts = await openParts(file);
  let { text, images } = await readText(parts);

  const notices = [];
  if (text.length > maxTextChars) {
    const line = text.lastIndexOf("\n", maxTextChars);
    const cut = line > maxTextChars * 0.9 ? line : maxTextChars;
    notices.push(`it is too long, so only the first ${Math.max(1, Math.floor((cut / text.length) * 100))}% of the text was included`);
    text = text.slice(0, cut).replace(/\uE000\d*$/, "");
  }

  const sent = [];
  const known = new Map(); // what to write for a picture, for when it is used again
  let skipped = 0;
  let unreadable = 0;
  const labels = new Map();
  for (const [, n] of text.matchAll(imageMarks)) {
    if (cancelled()) return null;
    const { path, key, alt, small } = images[n];
    // Shown small here, it may be larger elsewhere.
    let label = small ? "" : path && known.get(key);
    if (label === undefined) {
      const about = alt ? `: ${alt}` : "";
      const image = !path ? null : sent.length < maxImages ? await openImage(file, parts.zip, path) : "skipped";
      if (image === "small") {
        label = "";
      } else if (image === "skipped") {
        skipped++;
        label = `[picture, left out${about}]`;
      } else if (!image) {
        unreadable++;
        label = `[picture or chart that could not be read${about}]`;
      } else {
        sent.push(new File([image], `${file.name}, image ${sent.length + 1}`, { type: image.type }));
        label = `[image ${sent.length}${about}]`;
      }
      if (path) known.set(key, label);
    }
    labels.set(n, label);
  }
  if (cancelled()) return null;
  text = text.replace(imageMarks, (_, n) => labels.get(n)).trim();
  if (!text) throw new Error("there is nothing to read in this document");

  if (skipped) notices.push(`only the first ${maxImages} pictures were included; ${skipped} more ${skipped === 1 ? "was" : "were"} left out`);
  if (unreadable) notices.push(`${unreadable} ${unreadable === 1 ? "picture or chart" : "pictures or charts"} could not be read`);
  const notice = notices.join("; ");
  // First and last, as the model may overlook it in the middle of a long text.
  if (notice) text = `(Not the whole document: ${notice}.)\n\n${text}\n\n(Not the whole document: ${notice}.)`;
  return { files: [new File([text], file.name, { type: "text/plain" }), ...sent], notice };
}
