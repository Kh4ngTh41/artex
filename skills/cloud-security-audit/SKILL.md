---
name: cloud-security-audit
description: "Invoke this skill when the task is a security audit of a cloud environment, covering IAM, network security, data protection, logging and compliance on AWS, Azure and GCP, plus automated audit tools (Scout Suite, Prowler, CloudSploit, Pacu)."
---

<!-- Ported from AntiFox (AGPL-3.0), skills/cloud-security-audit -->

# Cloud Security Audit

## Overview

A cloud security audit is an important step in assessing the security of a cloud environment. This skill provides methods, tools and best practices for cloud security audits, covering the major cloud platforms such as AWS, Azure and GCP.

## Audit Scope

### 1. Identity and Access Management

**Checks:**
- IAM policy configuration
- User permissions
- Role permissions
- Access key management

### 2. Network Security

**Checks:**
- Security group configuration
- Network ACLs
- VPC configuration
- Traffic encryption

### 3. Data Security

**Checks:**
- Data encryption
- Key management
- Backup strategy
- Data classification

### 4. Compliance

**Checks:**
- Compliance frameworks
- Audit logs
- Monitoring and alerting
- Incident response

## AWS Security Audit

### IAM Audit

**Check IAM policies:**
```bash
# List all IAM users
aws iam list-users

# List all IAM policies
aws iam list-policies

# Check user permissions
aws iam list-user-policies --user-name username
aws iam list-attached-user-policies --user-name username

# Check role permissions
aws iam list-role-policies --role-name rolename
```

**Common issues:**
- Excessive permissions
- Unused access keys
- Weak password policy
- MFA not enabled

### S3 Security Audit

**Check S3 buckets:**
```bash
# List all buckets
aws s3 ls

# Check bucket policy
aws s3api get-bucket-policy --bucket bucketname

# Check bucket ACL
aws s3api get-bucket-acl --bucket bucketname

# Check bucket encryption
aws s3api get-bucket-encryption --bucket bucketname
```

**Common issues:**
- Public access
- Not encrypted
- Versioning not enabled
- Logging not enabled

### Security Group Audit

**Check security groups:**
```bash
# List all security groups
aws ec2 describe-security-groups

# Check open ports
aws ec2 describe-security-groups --group-ids sg-xxx
```

**Common issues:**
- 0.0.0.0/0 open
- Unnecessary ports open
- Overly permissive rules

### CloudTrail Audit

**Check audit logs:**
```bash
# List all trails
aws cloudtrail describe-trails

# Check log file integrity
aws cloudtrail get-trail-status --name trailname
```

## Azure Security Audit

### Subscriptions and Resource Groups

**Check subscriptions:**
```bash
# List all subscriptions
az account list

# Check resource groups
az group list
```

### Network Security Groups

**Check NSGs:**
```bash
# List all NSGs
az network nsg list

# Check NSG rules
az network nsg rule list --nsg-name nsgname --resource-group rgname
```

### Storage Accounts

**Check storage accounts:**
```bash
# List all storage accounts
az storage account list

# Check access policy
az storage account show --name accountname --resource-group rgname
```

## GCP Security Audit

### Projects and Organizations

**Check projects:**
```bash
# List all projects
gcloud projects list

# Check IAM policy
gcloud projects get-iam-policy project-id
```

### Compute Engine

**Check instances:**
```bash
# List all instances
gcloud compute instances list

# Check firewall rules
gcloud compute firewall-rules list
```

### Storage

**Check buckets:**
```bash
# List all buckets
gsutil ls

# Check bucket permissions
gsutil iam get gs://bucketname
```

## Automation Tools

### Scout Suite

```bash
# AWS audit
scout aws

# Azure audit
scout azure

# GCP audit
scout gcp
```

### Prowler

```bash
# AWS security audit
prowler -c check11,check12,check13

# Full audit
prowler
```

### CloudSploit

```bash
# Scan AWS account
cloudsploit scan aws

# Scan Azure subscription
cloudsploit scan azure
```

### Pacu

```bash
# AWS penetration testing framework
pacu
```

## Audit Checklist

### IAM Security
- [ ] Check user permissions
- [ ] Check role permissions
- [ ] Check access keys
- [ ] Check password policy
- [ ] Check MFA enablement

### Network Security
- [ ] Check security group/NSG rules
- [ ] Check VPC configuration
- [ ] Check network ACLs
- [ ] Check traffic encryption

### Data Security
- [ ] Check data encryption
- [ ] Check key management
- [ ] Check backup strategy
- [ ] Check data classification

### Compliance
- [ ] Check audit logs
- [ ] Check monitoring and alerting
- [ ] Check incident response
- [ ] Check compliance frameworks

## Common Security Issues

### 1. Excessive Permissions

**Problems:**
- IAM policies are too permissive
- Users hold administrator privileges
- Role permissions are too broad

**Remediation:**
- Principle of least privilege
- Review permissions regularly
- Use IAM policy simulation

### 2. Public Resources

**Problems:**
- Public S3 buckets
- Security groups open to 0.0.0.0/0
- Publicly accessible databases

**Remediation:**
- Restrict the access scope
- Use private networks
- Enable access control

### 3. Unencrypted Data

**Problems:**
- Storage not encrypted
- Transport not encrypted
- Improper key management

**Remediation:**
- Enable encryption
- Use TLS/SSL
- Use a key management service

### 4. Missing Logs

**Problems:**
- Audit logging not enabled
- Logs not retained
- Logs not monitored

**Remediation:**
- Enable CloudTrail/Azure Monitor
- Set a log retention policy
- Configure monitoring and alerting

## Best Practices

### 1. Least Privilege

- Grant only the necessary permissions
- Review permissions regularly
- Use IAM policy simulation

### 2. Defense in Depth

- Network-layer protection
- Application-layer protection
- Data-layer protection

### 3. Monitoring and Alerting

- Enable audit logging
- Configure monitoring and alerting
- Establish an incident response process

### 4. Compliance

- Follow compliance frameworks
- Conduct regular security audits
- Document security policies

## Notes

- Audit only in authorized environments
- Avoid impacting production environments
- Be aware of differences between cloud platforms
- Conduct security audits regularly
