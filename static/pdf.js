// Reads PDFs in the browser with PDF.js. Loaded by app.js on the first PDF only.
import * as pdfjs from "/vendor/pdfjs/pdf.min.mjs";

pdfjs.GlobalWorkerOptions.workerSrc = "/vendor/pdfjs/pdf.worker.min.mjs";

const maxPdfBytes = 50 * 1024 * 1024; // it is read into memory, also on phones
const maxTextChars = 60000; // about 20,000 tokens, which go to the model again every turn
const maxScanPages = 10; // up to about 2,000 tokens each
// A page with fewer letters and digits than this may be a scan, perhaps with a page
// number or the name of the scanner app as its only text.
const minPageText = 100;

function openError(e) {
  if (e.name === "PasswordException") return new Error("this PDF is protected with a password; save a copy without one and attach that");
  if (e.name === "InvalidPDFException") return new Error("this file is damaged or not a PDF");
  return e;
}

// The text of a page, with what was filled in on forms, which is stored separately.
async function pageText(page) {
  const { items } = await page.getTextContent();
  const text = items.map((item) => item.str + (item.hasEOL ? "\n" : "")).join("");
  const fields = (await page.getAnnotations())
    .filter((a) => (a.fieldType === "Tx" || a.fieldType === "Ch") && !a.password && String(a.fieldValue ?? "").trim())
    .map((a) => `${a.alternativeText || a.fieldName}: ${a.fieldValue}`);
  if (fields.length) fields.unshift("Filled in on the form:");
  return [text.trim(), ...fields].filter(Boolean).join("\n");
}

function isBlank(canvas) {
  const { data } = canvas.getContext("2d").getImageData(0, 0, canvas.width, canvas.height);
  let dark = 0;
  for (let i = 0; i < data.length; i += 4) {
    if (data[i] + data[i + 1] + data[i + 2] < 600) dark++;
  }
  return dark < data.length / 4 / 20000; // a few specks of dust
}

// Draws a page and returns it as a JPEG, or null if there is nothing on it.
async function pageImage(page, maxPixels, maxBytes) {
  const size = page.getViewport({ scale: 1 });
  const viewport = page.getViewport({ scale: Math.sqrt(maxPixels / (size.width * size.height)) });
  const canvas = document.createElement("canvas");
  canvas.width = Math.max(1, Math.floor(viewport.width));
  canvas.height = Math.max(1, Math.floor(viewport.height));
  try {
    // Drawing for the screen stops while the browser tab is in the background.
    await page.render({ canvas, viewport, intent: "print" }).promise;
    if (isBlank(canvas)) return null;
    for (const quality of [0.9, 0.7, 0.4]) {
      const blob = await new Promise((resolve) => canvas.toBlob(resolve, "image/jpeg", quality));
      if (blob && blob.size <= maxBytes) return blob;
    }
    throw new Error(`page ${page.pageNumber} could not be turned into an image`);
  } finally {
    canvas.width = canvas.height = 0; // phones are slow to free this memory
  }
}

// Returns the files to send for a PDF: one with its text, and an image of each page
// that has little or no text. notice tells the user what was left out, if anything;
// the model reads the same in the text. Returns null once cancelled() is true.
export async function readPdf(file, { maxPixels, maxBytes, cancelled }) {
  if (file.size > maxPdfBytes) throw new Error("larger than 50 MB");
  const task = pdfjs.getDocument({
    data: new Uint8Array(await file.arrayBuffer()),
    cMapUrl: "/vendor/pdfjs/cmaps/",
    standardFontDataUrl: "/vendor/pdfjs/standard_fonts/",
    wasmUrl: "/vendor/pdfjs/wasm/",
    useWasm: false, // our Content-Security-Policy blocks it; there are JavaScript versions
    verbosity: 0,
  });
  try {
    const doc = await task.promise.catch((e) => { throw openError(e); });
    const count = doc.numPages;
    const parts = [];
    const images = [];
    const skipped = []; // scanned pages over the limit
    let hasText = false;
    let length = 0;
    let cutAt = 0;
    for (let n = 1; n <= count && !cutAt; n++) {
      if (cancelled()) return null;
      const page = await doc.getPage(n);
      let text = await pageText(page);
      if (length + text.length > maxTextChars) {
        text = text.slice(0, maxTextChars - length);
        cutAt = n;
      }
      length += text.length;
      hasText ||= text !== "";
      let note = "";
      if (!cutAt && (text.match(/[\p{L}\p{N}]/gu)?.length ?? 0) < minPageText) {
        // One page over the limit is drawn too, to not report blank pages as left out.
        const image = skipped.length ? null : await pageImage(page, maxPixels, maxBytes);
        if (image && images.length < maxScanPages) {
          images.push(new File([image], `${file.name}, page ${n} of ${count}`, { type: "image/jpeg" }));
          note = "(This page is attached as an image.)";
        } else if (image || (skipped.length && !text)) {
          skipped.push(n);
          note = "(This page is a scan and was left out.)";
        }
      }
      parts.push([`--- Page ${n} of ${count} ---`, text, note].filter(Boolean).join("\n"));
      page.cleanup();
    }
    if (cancelled()) return null;
    if (!hasText && !images.length) throw new Error("there is nothing to read in this PDF");

    const notices = [];
    if (cutAt) notices.push(cutAt < count ? `it is too long, so the text stops on page ${cutAt} of ${count}` : `it is too long, so the end of the last page (${count}) was left out`);
    if (skipped.length) notices.push(`only the first ${maxScanPages} scanned pages were included; the rest, from page ${skipped[0]}, were left out`);
    const notice = notices.join("; ");
    if (notice) {
      // First and last, as the model may overlook it in the middle of a long text.
      parts.unshift(`(Not the whole PDF: ${notice}.)`);
      parts.push(`(Not the whole PDF: ${notice}.)`);
    }
    // A plain scan needs no text file, unless it says that pages are missing.
    const files = hasText || notice ? [new File([parts.join("\n\n")], file.name, { type: "text/plain" })] : [];
    return { files: [...files, ...images], notice };
  } finally {
    task.destroy();
  }
}
