import assert from 'node:assert/strict';
import test from 'node:test';
import { validateWorkingMethodEntry } from '../working_methods.ts';

const base = {
  method_key: 'pip/offline',
  summary: 'Use the offline wheelhouse',
  commands: ['pip install --no-index'],
  recipe: 'pip install --no-index --find-links wheels',
  retire_when: 'never',
};

test('working method prose such as run-commit and run-ref is not a run id', () => {
  for (const recipe of [
    'inspect run-commit and run-ref before landing',
    'run-ref-a is not an attempt',
    'compare run-only against the trunk',
  ]) {
    assert.doesNotThrow(() => validateWorkingMethodEntry({ ...base, recipe }, 'wm'), recipe);
  }
});

test('real tillr run ids are still refused', () => {
  for (const recipe of [
    'see run-req-abc-a2 for the flags',
    'see run-req-x-a1-n2 for the flags',
    'resume run-req-a840c3511e-a4-n2 later',
    'see run-req-7d0820bcb294dac2e9313818856b1c19782036b8458e4046bc84325819e17a32-a1-n1-restart',
  ]) {
    assert.throws(() => validateWorkingMethodEntry({ ...base, recipe }, 'wm'), /names a run id/, recipe);
  }
});
