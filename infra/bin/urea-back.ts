#!/usr/bin/env node
import * as cdk from 'aws-cdk-lib';
import { UreaBackStack } from '../lib/urea-back-stack';

const app = new cdk.App();

function required(name: string): string {
  const value = app.node.tryGetContext(name);
  if (typeof value !== 'string' || value === '') {
    throw new Error(`Missing -c ${name}=... (see infra/README.md)`);
  }
  return value;
}

new UreaBackStack(app, 'UreaBack', {
  env: { account: process.env.CDK_DEFAULT_ACCOUNT, region: process.env.CDK_DEFAULT_REGION },
  frontOrigins: required('frontOrigins').split(',').map((o) => o.trim()),
  alertEmail: required('alertEmail'),
  monthlyBudgetUsd: Number(app.node.tryGetContext('monthlyBudgetUsd') ?? 5),
  reservedConcurrency: app.node.tryGetContext('reservedConcurrency')
    ? Number(app.node.tryGetContext('reservedConcurrency'))
    : undefined,
});
