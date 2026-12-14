import { describe, expect, it } from "vitest";

import { normalizeSyntaxLanguage } from "./syntaxLanguage";

describe("normalizeSyntaxLanguage", () => {
  it.each([
    ["shell", "bash"],
    ["sh", "bash"],
    ["yml", "yaml"],
    ["js", "javascript"],
    ["ts", "typescript"],
    ["md", "markdown"],
    ["html", "markup"],
    ["py", "python"],
    ["BASH", "bash"],
    ["json", "json"],
    ["constructor", "constructor"],
    ["__proto__", "__proto__"],
  ])("maps %s to %s", (language, expected) => {
    expect(normalizeSyntaxLanguage(language)).toBe(expected);
  });
});
