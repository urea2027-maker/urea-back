#!/usr/bin/env node
import * as cdk from 'aws-cdk-lib';
import { createUreaBackData } from '../lib/urea-back-data';

const app = new cdk.App();
const frontOrigins = app.node.tryGetContext('frontOrigins');
if (typeof frontOrigins !== 'string' || frontOrigins === '') {
  throw new Error('Missing -c frontOrigins=...');
}

const stack = new cdk.Stack(app, 'UreaBack', {
  env: { account: process.env.CDK_DEFAULT_ACCOUNT, region: process.env.CDK_DEFAULT_REGION },
});
cdk.Tags.of(stack).add('app', 'urea');
new cdk.CfnWaitConditionHandle(stack, 'RecoveryMarker');
createUreaBackData(stack, {
  frontOrigins: frontOrigins.split(',').map((origin: string) => origin.trim()),
  importShape: true,
});
