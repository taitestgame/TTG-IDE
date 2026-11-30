// ERTB anchors use @Lstart..Lend, which is not a project file mention.
export function extractFileMentions(prompt: string): string[] {
  if (prompt.startsWith('!patch ')) return [];
  const matches = [...prompt.matchAll(/@([a-zA-Z0-9_./\\-]+[.][a-zA-Z0-9]+)/g)];
  return [...new Set(matches.map(match => match[1]).filter(name => !/^L[0-9]+[.][.]L[0-9]+$/.test(name)))];
}
