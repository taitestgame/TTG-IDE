import { loader } from '@monaco-editor/react';
// Share only the resource promise. Editor/model ownership stays with the wrapper.
let startup: Promise<void> | undefined;
export function prepareMonaco(): Promise<void> {
  return startup ??= import('./monacoLocal').then(({ monaco }) => { loader.config({ monaco }); }).catch(error => { startup = undefined; throw error; });
}
