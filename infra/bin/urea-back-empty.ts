#!/usr/bin/env node
import * as cdk from 'aws-cdk-lib';

const app = new cdk.App();
const stack = new cdk.Stack(app, 'UreaBack', {
  env: { account: process.env.CDK_DEFAULT_ACCOUNT, region: process.env.CDK_DEFAULT_REGION },
});

cdk.Tags.of(stack).add('app', 'urea');
new cdk.CfnWaitConditionHandle(stack, 'RecoveryMarker');
