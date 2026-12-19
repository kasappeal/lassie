import { escapeHTML } from "./format.js";


  function renderInlineMarkdownSegment(text) {
    if (!text) return "";
    let out = "";
    let i = 0;
    const n = text.length;
    while (i < n) {
      if (text[i] === "`") {
        let tickLen = 1;
        while (i + tickLen < n && text[i + tickLen] === "`") {
          tickLen++;
        }
        const openRun = text.slice(i, i + tickLen);
        let searchFrom = i + tickLen;
        let closeIdx = -1;
        while (searchFrom < n) {
          const idx = text.indexOf(openRun, searchFrom);
          if (idx === -1) break;
          const prevIsTick = idx > 0 && text[idx - 1] === "`";
          const nextIsTick = idx + tickLen < n && text[idx + tickLen] === "`";
          if (!prevIsTick && !nextIsTick) {
            closeIdx = idx;
            break;
          }
          let skip = idx + tickLen;
          while (skip < n && text[skip] === "`") skip++;
          searchFrom = skip;
        }
        if (closeIdx > i + tickLen) {
          const inner = text.slice(i + tickLen, closeIdx);
          const paddedTicks = inner.startsWith(" ") && inner.endsWith(" ") && inner.trim().startsWith("`");
          if (tickLen > 1 || paddedTicks || (!/^\s/.test(inner) && !/\s$/.test(inner))) {
            out += `<span class="md-code"><span class="md-syntax">${openRun}</span>${escapeHTML(inner)}<span class="md-syntax">${openRun}</span></span>`;
            i = closeIdx + tickLen;
            continue;
          }
        }
        out += openRun;
        i += tickLen;
        continue;
      }
      if (text[i] === "[") {
        const bracketClose = text.indexOf("](", i + 1);
        if (bracketClose > i + 1 && !text.slice(i + 1, bracketClose).includes("[") && !text.slice(i + 1, bracketClose).includes("]") && !text.slice(i + 1, bracketClose).includes("\n")) {
          const urlStart = bracketClose + 2;
          if (text.startsWith("http://", urlStart) || text.startsWith("https://", urlStart)) {
            let j = urlStart;
            let parenDepth = 0;
            let urlEnd = -1;
            while (j < n && !/[\s<>[\]"']/.test(text[j])) {
              if (text[j] === "(") {
                parenDepth++;
              } else if (text[j] === ")") {
                if (parenDepth === 0) {
                  urlEnd = j;
                  break;
                }
                parenDepth--;
              }
              j++;
            }
            if (urlEnd > urlStart + 8 && parenDepth === 0) {
              const label = text.slice(i + 1, bracketClose);
              const urlStr = text.slice(urlStart, urlEnd);
              out += `<span class="md-link"><span class="md-syntax">[</span><span class="md-link-text">${escapeHTML(label)}</span><span class="md-syntax">](</span><span class="md-url">${escapeHTML(urlStr)}</span><span class="md-syntax">)</span></span>`;
              i = urlEnd + 1;
              continue;
            }
          }
        }
      }
      if ((text[i] === "h" && (text.startsWith("http://", i) || text.startsWith("https://", i))) && (i === 0 || /[\s([<>"']/.test(text[i - 1]))) {
        let j = i;
        let parenDepth = 0;
        while (j < n && !/[\s<>[\]"']/.test(text[j])) {
          if (text[j] === "(") {
            parenDepth++;
          } else if (text[j] === ")") {
            if (parenDepth === 0) break;
            parenDepth--;
          }
          j++;
        }
        let urlStr = text.slice(i, j);
        while (urlStr.length > 8) {
          if (/[.,;:!?]$/.test(urlStr)) {
            urlStr = urlStr.slice(0, -1);
            continue;
          }
          if (urlStr.endsWith(")")) {
            let balance = 0;
            for (let k = 0; k < urlStr.length; k++) {
              if (urlStr[k] === "(") balance++;
              else if (urlStr[k] === ")") balance--;
            }
            if (balance < 0) {
              urlStr = urlStr.slice(0, -1);
              continue;
            }
          }
          break;
        }
        if (urlStr.length > 8) {
          out += `<span class="md-url">${escapeHTML(urlStr)}</span>`;
          i += urlStr.length;
          continue;
        }
      }
      if (text.startsWith("**", i)) {
        if (i + 2 < n && !/\s/.test(text[i + 2])) {
          const closeIdx = text.indexOf("**", i + 2);
          if (closeIdx > i + 2 && !/\s/.test(text[closeIdx - 1])) {
            const inner = text.slice(i + 2, closeIdx);
            out += `<span class="md-bold"><span class="md-syntax">**</span>${escapeHTML(inner)}<span class="md-syntax">**</span></span>`;
            i = closeIdx + 2;
            continue;
          }
        }
      }
      if (text[i] === "_" && (i === 0 || /[\s([<>"']/.test(text[i - 1])) && i + 1 < n && !/\s/.test(text[i + 1])) {
        let searchFrom = i + 1;
        let closeIdx = -1;
        while (searchFrom < n) {
          const idx = text.indexOf("_", searchFrom);
          if (idx === -1) break;
          if (/\s/.test(text[idx - 1])) break;
          const afterChar = idx + 1 < n ? text[idx + 1] : "";
          if (idx > i + 1 && (!afterChar || /[\s.,;:!?)\]>'"`]/.test(afterChar))) {
            closeIdx = idx;
            break;
          }
          searchFrom = idx + 1;
        }
        if (closeIdx > i + 1) {
          const inner = text.slice(i + 1, closeIdx);
          out += `<span class="md-italic"><span class="md-syntax">_</span>${escapeHTML(inner)}<span class="md-syntax">_</span></span>`;
          i = closeIdx + 1;
          continue;
        }
      }
      if (text[i] === "*" && text[i + 1] !== "*" && (i === 0 || /[\s([<>"']/.test(text[i - 1])) && i + 1 < n && !/\s/.test(text[i + 1])) {
        let searchFrom = i + 1;
        let closeIdx = -1;
        while (searchFrom < n) {
          const idx = text.indexOf("*", searchFrom);
          if (idx === -1) break;
          if (text[idx + 1] === "*") {
            let skip = idx + 2;
            while (skip < n && text[skip] === "*") skip++;
            searchFrom = skip;
            continue;
          }
          if (/\s/.test(text[idx - 1])) break;
          const afterChar = idx + 1 < n ? text[idx + 1] : "";
          if (idx > i + 1 && (!afterChar || /[\s.,;:!?)\]>'"`]/.test(afterChar))) {
            closeIdx = idx;
            break;
          }
          searchFrom = idx + 1;
        }
        if (closeIdx > i + 1) {
          const inner = text.slice(i + 1, closeIdx);
          out += `<span class="md-bold md-italic"><span class="md-syntax">*</span>${escapeHTML(inner)}<span class="md-syntax">*</span></span>`;
          i = closeIdx + 1;
          continue;
        }
      }
      out += escapeHTML(text[i]);
      i++;
    }
    return out;
  }

  function renderMarkdownLine(line) {
    const bqMatch = line.match(/^(>[ \t]?)(.*)$/);
    if (bqMatch) {
      return `<span class="md-quote"><span class="md-syntax">${escapeHTML(bqMatch[1])}</span>${renderInlineMarkdownSegment(bqMatch[2])}</span>`;
    }
    return renderInlineMarkdownSegment(line);
  }

  function renderMarkdownOutsideFences(chunk) {
    if (!chunk) return "";
    return chunk.split("\n").map(renderMarkdownLine).join("\n");
  }

  export function renderComposerMarkdownHTML(raw) {
    const text = String(raw === null || raw === undefined ? "" : raw);
    if (!text) return "";
    let out = "";
    let pos = 0;
    const fenceRe = /(^|\n)(```[^\n]*\n[\s\S]*?(?:\n```(?=\n|$)|$)|```$(?!\n))/g;
    let m;
    while ((m = fenceRe.exec(text)) !== null) {
      const blockStart = m.index + m[1].length;
      if (blockStart > pos) {
        out += renderMarkdownOutsideFences(text.slice(pos, blockStart));
      }
      const block = m[2];
      const hasClosing = block.length >= 7 && /\n```$/.test(block);
      const inner = hasClosing ? block.slice(3, -3) : block.slice(3);
      out += `<span class="md-codeblock"><span class="md-syntax">\`\`\`</span>${escapeHTML(inner)}${hasClosing ? `<span class="md-syntax">\`\`\`</span>` : ""}</span>`;
      pos = blockStart + block.length;
    }
    if (pos < text.length) {
      out += renderMarkdownOutsideFences(text.slice(pos));
    }
    if (text.endsWith("\n")) {
      out += "\n";
    }
    return out;
  }
