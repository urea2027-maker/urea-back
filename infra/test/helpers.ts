import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import * as cdk from 'aws-cdk-lib';
import { Template } from 'aws-cdk-lib/assertions';
import { UreaBackStack, UreaBackStackProps } from '../lib/urea-back-stack';

function fakeLambdaDir(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'urea-lambda-'));
  fs.writeFileSync(path.join(dir, 'bootstrap'), '#!/bin/sh\n');
  return dir;
}

/** Synthesizes the stack with valid defaults; override what a test is about. */
export function build(overrides: Partial<UreaBackStackProps> = {}): Template {
  const app = new cdk.App();
  const stack = new UreaBackStack(app, 'Test', {
    frontOrigins: ['https://app.urea.example'],
    alertEmail: 'ops@urea.example',
    monthlyBudgetUsd: 5,
    lambdaDir: fakeLambdaDir(),
    ...overrides,
  });
  return Template.fromStack(stack);
}
