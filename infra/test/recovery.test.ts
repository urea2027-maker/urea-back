import * as cdk from 'aws-cdk-lib';
import { Template } from 'aws-cdk-lib/assertions';
import { createUreaBackData } from '../lib/urea-back-data';

describe('retained resource import template', () => {
  test('keeps the existing logical IDs and imports only the retained data resources', () => {
    const app = new cdk.App();
    const stack = new cdk.Stack(app, 'UreaBack');
    createUreaBackData(stack, {
      frontOrigins: ['https://app.urea.example'],
      importShape: true,
    });

    const template = Template.fromStack(stack);
    const resources = template.toJSON().Resources;
    expect(Object.keys(resources)).toEqual(expect.arrayContaining([
      'TableCD117FA1',
      'PhotosB9552D0D',
      'Users0A0EEA89',
    ]));
    expect(Object.values(resources).map((resource: any) => resource.Type).sort()).toEqual([
      'AWS::Cognito::UserPool',
      'AWS::DynamoDB::Table',
      'AWS::S3::Bucket',
    ]);
    template.resourceCountIs('AWS::S3::BucketPolicy', 0);
    const userPool = Object.values(resources).find((resource: any) => resource.Type === 'AWS::Cognito::UserPool') as any;
    expect(userPool.Properties.UserPoolName).toBe('urea-users');
    expect(userPool.Properties.Schema).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ Name: 'picture' })]),
    );
  });
});
