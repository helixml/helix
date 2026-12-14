const SYNTAX_LANGUAGE_ALIASES: Record<string, string> = {
  cs: "csharp",
  dockerfile: "docker",
  golang: "go",
  html: "markup",
  js: "javascript",
  md: "markdown",
  plaintext: "text",
  py: "python",
  rb: "ruby",
  shell: "bash",
  sh: "bash",
  svg: "markup",
  ts: "typescript",
  txt: "text",
  xml: "markup",
  yml: "yaml",
  zsh: "bash",
};

export const normalizeSyntaxLanguage = (language: string): string => {
  const normalizedLanguage = language.toLowerCase();
  return Object.prototype.hasOwnProperty.call(
    SYNTAX_LANGUAGE_ALIASES,
    normalizedLanguage,
  )
    ? SYNTAX_LANGUAGE_ALIASES[normalizedLanguage]
    : normalizedLanguage;
};
