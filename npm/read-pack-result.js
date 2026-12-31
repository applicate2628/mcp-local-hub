"use strict";

function parseNpmPackResult(raw, { name, version, filename }) {
  const result = JSON.parse(raw);
  let row;
  if (Array.isArray(result)) {
    if (result.length === 1) {
      row = result[0];
    }
  } else if (result !== null && typeof result === "object") {
    // npm also reports pack results by package name.
    if (Object.keys(result).length === 1 && Object.hasOwn(result, name)) {
      row = result[name];
    }
  }
  if (!row || typeof row !== "object" || Array.isArray(row) ||
      row.name !== name || row.version !== version || row.filename !== filename) {
    throw new Error(`Unexpected npm pack result for ${name}@${version}`);
  }
  return row;
}

module.exports = { parseNpmPackResult };
