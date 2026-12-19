/**
 * Prepares untrusted email HTML for display.
 *
 * Email HTML is hostile: scripts, tracking pixels, forged layouts. It is
 * shown in two layers:
 *
 *  1. This sanitizer (defense in depth) parses the HTML and strips scripts,
 *     frames, plugins, forms, event handlers and every reference to remote
 *     content.
 *  2. The result is rendered in an iframe with `sandbox=""` (no scripts, no
 *     same-origin, opaque origin) and the restrictive CSP embedded here, which
 *     blocks any network load that survived step 1.
 */
const CSP =
  "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; " +
  "form-action 'none'; base-uri 'none'; frame-ancestors 'none'";

const DROP_ELEMENTS = [
  'script',
  'noscript',
  'iframe',
  'frame',
  'frameset',
  'object',
  'embed',
  'applet',
  'form',
  'input',
  'button',
  'textarea',
  'select',
  'option',
  'link',
  'meta',
  'base',
  'template',
  'audio',
  'video',
  'source',
  'track',
  'canvas',
  'portal'
];

const URL_ATTRIBUTES = ['href', 'src', 'action', 'formaction', 'srcset', 'xlink:href', 'background', 'poster', 'data'];

function isDataUrl(value: string): boolean {
  return /^\s*data:image\//i.test(value);
}

function sanitize(root: Document): void {
  for (const tag of DROP_ELEMENTS) {
    // `style` is kept: inline CSS is harmless under the CSP.
    for (const el of Array.from(root.querySelectorAll(tag))) {
      el.remove();
    }
  }
  for (const el of Array.from(root.querySelectorAll('*'))) {
    for (const attr of Array.from(el.attributes)) {
      const name = attr.name.toLowerCase();
      if (name.startsWith('on') || name === 'srcdoc' || name === 'sandbox') {
        // Event handlers and nested browsing-context loaders.
        el.removeAttribute(attr.name);
        continue;
      }
      if (name === 'style') {
        // Inline CSS stays, minus url() references (the CSP blocks them anyway).
        if (/url\s*\(/i.test(attr.value)) {
          el.setAttribute('style', attr.value.replace(/url\s*\([^)]*\)/gi, 'none'));
        }
        continue;
      }
      if (URL_ATTRIBUTES.includes(name)) {
        // Only inline (data:) images keep a source. Everything else — remote
        // images, trackers, anchors that would navigate the sandbox, form
        // targets — loses its reference.
        if (!(name === 'src' && isDataUrl(attr.value))) {
          el.removeAttribute(attr.name);
        }
        continue;
      }
      if (name === 'target' || name === 'rel' || name === 'ping' || name === 'usemap' || name === 'ismap') {
        el.removeAttribute(attr.name);
      }
    }
  }
}

/** Turns raw email HTML into a self-contained, locked-down document for an iframe's srcdoc. */
export function emailHtmlToSrcdoc(html: string): string {
  let body = '';
  try {
    const doc = new DOMParser().parseFromString(html, 'text/html');
    sanitize(doc);
    body = doc.body.innerHTML;
  } catch {
    body = '';
  }
  const light =
    '<style>:root{color-scheme:light}body{margin:0;padding:12px 14px;color:#111;background:#fff;' +
    'font-family:-apple-system,BlinkMacSystemFont,system-ui,sans-serif;font-size:15px;line-height:1.5;' +
    'overflow-wrap:anywhere}img{max-width:100%;height:auto}table{max-width:100%}pre{white-space:pre-wrap;' +
    'overflow-wrap:anywhere}a{color:#0b57d0}</style>';
  return (
    '<!doctype html><html><head><meta charset="utf-8">' +
    `<meta http-equiv="Content-Security-Policy" content="${CSP}">` +
    light +
    `</head><body>${body}</body></html>`
  );
}
