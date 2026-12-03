import * as cdk from 'aws-cdk-lib';
import * as cognito from 'aws-cdk-lib/aws-cognito';
import * as dynamodb from 'aws-cdk-lib/aws-dynamodb';
import * as s3 from 'aws-cdk-lib/aws-s3';
import { Construct } from 'constructs';

export const TTL_ATTRIBUTE = 'ttl';
export const ORDERS_BY_DRIVER_INDEX = 'lsi1';
export const ORDERS_BY_DRIVER_SORT_KEY = 'lsi1sk';

export interface UreaBackDataProps {
  frontOrigins: string[];
  importShape?: boolean;
}

export function createUreaBackData(scope: Construct, props: UreaBackDataProps) {
  const table = new dynamodb.Table(scope, 'Table', {
    partitionKey: { name: 'pk', type: dynamodb.AttributeType.STRING },
    sortKey: { name: 'sk', type: dynamodb.AttributeType.STRING },
    billingMode: dynamodb.BillingMode.PAY_PER_REQUEST,
    maxReadRequestUnits: 200,
    maxWriteRequestUnits: 100,
    timeToLiveAttribute: TTL_ATTRIBUTE,
    pointInTimeRecoverySpecification: { pointInTimeRecoveryEnabled: true },
    deletionProtection: true,
    removalPolicy: cdk.RemovalPolicy.RETAIN,
  });
  table.addLocalSecondaryIndex({
    indexName: ORDERS_BY_DRIVER_INDEX,
    sortKey: { name: ORDERS_BY_DRIVER_SORT_KEY, type: dynamodb.AttributeType.STRING },
    projectionType: dynamodb.ProjectionType.ALL,
  });

  const photos = new s3.Bucket(scope, 'Photos', {
    blockPublicAccess: s3.BlockPublicAccess.BLOCK_ALL,
    encryption: s3.BucketEncryption.S3_MANAGED,
    enforceSSL: !props.importShape,
    objectOwnership: s3.ObjectOwnership.BUCKET_OWNER_ENFORCED,
    removalPolicy: cdk.RemovalPolicy.RETAIN,
    lifecycleRules: [{ abortIncompleteMultipartUploadAfter: cdk.Duration.days(1) }],
    cors: props.importShape ? undefined : [
      {
        allowedOrigins: props.frontOrigins,
        allowedMethods: [s3.HttpMethods.PUT],
        allowedHeaders: ['content-type', 'content-length'],
        maxAge: 600,
      },
      {
        allowedOrigins: props.frontOrigins,
        allowedMethods: [s3.HttpMethods.GET],
        allowedHeaders: [],
        maxAge: 600,
      },
    ],
  });

  const userPool = new cognito.UserPool(scope, 'Users', {
    userPoolName: 'urea-users',
    selfSignUpEnabled: false,
    signInAliases: { email: true },
    autoVerify: { email: true },
    standardAttributes: {
      email: { required: true, mutable: true },
      fullname: { required: true, mutable: true },
      ...(!props.importShape ? { profilePicture: { mutable: true } } : {}),
    },
    customAttributes: {
      role: new cognito.StringAttribute({ minLen: 1, maxLen: 20, mutable: true }),
      companyId: new cognito.StringAttribute({ minLen: 1, maxLen: 40, mutable: true }),
    },
    passwordPolicy: {
      minLength: 12,
      requireLowercase: true,
      requireUppercase: true,
      requireDigits: true,
      requireSymbols: true,
      tempPasswordValidity: cdk.Duration.days(3),
    },
    accountRecovery: cognito.AccountRecovery.EMAIL_ONLY,
    deletionProtection: true,
    removalPolicy: cdk.RemovalPolicy.RETAIN,
  });

  return { table, photos, userPool };
}
