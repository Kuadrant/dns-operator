# Configuring a DNS Provider 

In order to be able to interact with supported DNS providers, Kuadrant needs a credential that it can use.

Credentials are expected to reside in a secret. The secret name can be specified in the `DNSRecord.Spec.ProviderRef` or the secret can have `kuadrant.io/default-provider=true` label. The secret that got assigned to the DNSRecord will be specified in the `Status.ProfiverRef`.

## Supported Providers

Kuadrant Supports the following DNS providers currently

- AWS Route 53 (aws)
- Google Cloud DNS (gcp)
- Azure (azure)
- CoreDNS (coredns)
- Endpoint (endpoint)

### AWS Route 53 Provider

Kuadrant expects a `Secret` with a credential. Below is an example for AWS Route 53. It is important to set the secret type to `aws`:


```bash
kubectl create secret generic my-aws-credentials \
  --namespace=kuadrant-dns-system \
  --type=kuadrant.io/aws \
  --from-literal=AWS_ACCESS_KEY_ID=XXXX \
  --from-literal=AWS_REGION=eu-west-1 \
  --from-literal=AWS_SECRET_ACCESS_KEY=XXX
```

| Key                      | Example Value           | Description                                           |
|--------------------------|-------------------------|-------------------------------------------------------|
| `AWS_REGION`             | `eu-west-1`             | AWS Region                                            |
| `AWS_ACCESS_KEY_ID`      | `XXXX`                  | AWS Access Key ID (see note on permissions below)     |
| `AWS_SECRET_ACCESS_KEY`  | `XXXX`                  | AWS Secret Access Key                                 |

#### AWS IAM Permissions Required 
We have tested using the available policy `AmazonRoute53FullAccess` however it should also be possible to restrict the credential down to a particular zone. More info can be found in the AWS docs:

[https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/access-control-managing-permissions.html](https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/access-control-managing-permissions.html)

By default, Kuadrant will list the available zones and find the matching zone based on the listener host in the gateway listener. If it finds more than one matching zone for a given listener host, it will not update any of those zones. 
When providing a credential you should limit that credential down to just have write access to the zones you want Kuadrant to manage. Below is an example of a an AWS policy for doing this type of thing:

```
{
    "Version": "2012-10-17",
    "Statement": [
        {
            "Sid": "VisualEditor0",
            "Effect": "Allow",
            "Action": [
                "route53:ListTagsForResources",
                "route53:GetHealthCheckLastFailureReason",
                "route53:GetHealthCheckStatus",
                "route53:GetChange",
                "route53:GetHostedZone",
                "route53:ChangeResourceRecordSets",
                "route53:ListResourceRecordSets",
                "route53:GetHealthCheck",
                "route53:UpdateHostedZoneComment",
                "route53:UpdateHealthCheck",
                "route53:CreateHealthCheck",
                "route53:DeleteHealthCheck",
                "route53:ListTagsForResource",
                "route53:ListHealthChecks",
                "route53:GetGeoLocation",
                "route53:ListGeoLocations",
                "route53:ListHostedZonesByName",
                "route53:GetHealthCheckCount"
            ],
            "Resource": [
                "arn:aws:route53:::hostedzone/Z08187901Y93585DDGM6K",
                "arn:aws:route53:::healthcheck/*",
                "arn:aws:route53:::change/*"
            ]
        },
        {
            "Sid": "VisualEditor1",
            "Effect": "Allow",
            "Action": [
                "route53:ListHostedZones"
            ],
            "Resource": "*"
        }
    ]
}
```


### Google Cloud DNS Provider

Kuadant expects a secret with a credential. Below is an example for Google DNS. It is important to set the secret type to `gcp`:

```bash
kubectl create secret generic my-test-gcp-credentials \
  --namespace=kuadrant-dns-system \
  --type=kuadrant.io/gcp \
  --from-literal=PROJECT_ID=xxx \
  --from-file=GOOGLE=$HOME/.config/gcloud/application_default_credentials.json
```

| Env Var      | Example Value                                                                                  | Description                                                                                                           |
|--------------|------------------------------------------------------------------------------------------------|-----------------------------------------------------------------------------------------------------------------------|
| `GOOGLE`     | `{"client_id": "***","client_secret": "***","refresh_token": "***","type": "authorized_user"}` | This is the JSON created from either the credential created by the `gcloud` CLI, or the JSON from the Service account |
| `PROJECT_ID` | `my_project_id`                                                                                | ID to the Google project                                                                                              |


#### Google Cloud DNS Access permissions required

We have tested with the `dns.admin` role. See for more details:

[https://cloud.google.com/dns/docs/access-control#dns.admin](https://cloud.google.com/dns/docs/access-control#dns.admin)


### Azure Cloud DNS Provider

Kuadrant expects a `Secret` with a credential. Below is an example for Azure. It is important to set the secret type to `azure`:

We recommend creating a new service principal for managing DNS. [Azure Service Principal Docs](https://learn.microsoft.com/en-us/entra/identity-platform/app-objects-and-service-principals?tabs=browser#service-principal-object)

```
# Create the service principal
$ DNS_NEW_SP_NAME=kuadrantDnsPrincipal
$ DNS_SP=$(az ad sp create-for-rbac --name $DNS_NEW_SP_NAME)
$ DNS_SP_APP_ID=$(echo $DNS_SP | jq -r '.appId')
$ DNS_SP_PASSWORD=$(echo $DNS_SP | jq -r '.password')

```


#### Azure Cloud DNS Access permissions required


You will need to grant read and contributor access to the zone(s) you want managed for the service principal you are using.


1)  fetch DNS id used to grant access to the service principal

    ```bash
    DNS_ID=$(az network dns zone show --name example.com \
     --resource-group ExampleDNSResourceGroup --query "id" --output tsv)
    
    # get yor resource group id
    
    RESOURCE_GROUP_ID=az group show --resource-group ExampleDNSResourceGroup | jq ".id" -r
    ``` 

2) provide reader access to the resource group
    ```bash
    az role assignment create --role "Reader" --assignee $DNS_SP_APP_ID --scope $DNS_ID
    ```

3) provide contributor access to DNS Zone itself
    ```bash
    $ az role assignment create --role "Contributor" --assignee $DNS_SP_APP_ID --scope $DNS_ID
    ```

4) As we are setting up advanced traffic rules for GEO and Weighted responses, you will also need to grant traffic manager access:

    ```bash
    az role assignment create --role "Traffic Manager Contributor" --assignee $DNS_SP_APP_ID --scope $RESOURCE_GROUP_ID
    ```
    
    ```bash
    cat <<-EOF > /local/path/to/azure.json
    {
      "tenantId": "$(az account show --query tenantId -o tsv)",
      "subscriptionId": "$(az account show --query id -o tsv)",
      "resourceGroup": "ExampleDNSResourceGroup",
      "aadClientId": "$DNS_SP_APP_ID",
      "aadClientSecret": "$DNS_SP_PASSWORD"
    }
    EOF
    ```

5) Finally setup the secret with the credential azure.json file

    ```bash
    kubectl create secret generic my-test-azure-credentials \
      --namespace=kuadrant-dns-system \
      --type=kuadrant.io/azure \
      --from-file=azure.json=/local/path/to/azure.json
    ```

### CoreDNS Provider

CoreDNS provider enables self-hosted DNS using CoreDNS in Kubernetes. Unlike cloud providers, it requires configuration (zones and nameservers) rather than only supplying authentication credentials.

Kuadrant expects a `Secret` with zone and nameserver configuration. Below is an example for CoreDNS. It is important to set the secret type to `coredns`:

```bash
kubectl create secret generic my-coredns-credentials \
  --namespace=kuadrant-dns-system \
  --type=kuadrant.io/coredns \
  --from-literal=ZONES=example.com \
  --from-literal=NAMESERVERS=ns1.example.com,ns2.example.com
```

| Key           | Example Value                      | Description                                    |
|---------------|------------------------------------|------------------------------------------------|
| `ZONES`       | `example.com`                      | (Required) DNS zone this provider manages                 |
| `NAMESERVERS` | `ns1.example.com,ns2.example.com`  | (Optional) Comma-separated list of authoritative nameservers for the zone. Only required for DNS Groups feature (active-passive failover). |

**Note:** The CoreDNS provider does not require authentication credentials. It only needs to know which zone it manages (`ZONES` field is required). 

For setting the secret as the default provider in a namespace, add the `kuadrant.io/default-provider=true` label:

```bash
kubectl label secret my-coredns-credentials \
  -n kuadrant-dns-system \
  kuadrant.io/default-provider=true
```

### Endpoint Provider

The endpoint provider does not talk to an external DNS service. It treats Kubernetes resources as DNS zones and stores the records for a zone in the `spec.endpoints` list of that resource. By default the resources are `DNSRecord`s, which is how the [DNS record delegation](dns_record_delegation.md) feature gathers the records of an authoritative record. In that case the operator creates the provider secret for you, so you normally do not need to set this provider up by hand.

Kuadrant expects a `Secret` of type `kuadrant.io/endpoint`. There are no required keys:

```bash
kubectl create secret generic my-endpoint-provider \
  --namespace=kuadrant-dns-system \
  --type=kuadrant.io/endpoint
```

| Key                          | Default                            | Description                                                                              |
|------------------------------|------------------------------------|------------------------------------------------------------------------------------------|
| `ENDPOINT_GVR`               | `kuadrant.io/v1alpha1.dnsrecords`  | (Optional) The resource (`group/version.resource`) whose objects are used as zones       |
| `ENDPOINT_ZONE_RECORD_LABEL` | `kuadrant.io/zone-record=true`     | (Optional) Label selector used to find the objects that are available as zones. Only equality terms (`key=value`, `key==value`) are honoured; set-based terms such as `!key` or `key in (a,b)` are ignored, so do not use them to exclude zones |

#### Specifying it from a DNSRecord

Reference the secret in `spec.providerRef`, or label it with `kuadrant.io/default-provider=true`, the same as for the other providers:

```yaml
apiVersion: kuadrant.io/v1alpha1
kind: DNSRecord
metadata:
  name: my-record
  namespace: kuadrant-dns-system
spec:
  rootHost: example.com
  providerRef:
    name: my-endpoint-provider
  endpoints:
    - dnsName: www.example.com
      recordType: A
      targets:
        - 192.0.2.1
```

The secret must be in the same namespace as the `DNSRecord`, and the zone objects are looked up in that namespace. For the example above there must also be a `DNSRecord` labelled `kuadrant.io/zone-record=true` with `spec.rootHost: example.com` to act as the zone.

#### What to expect

- Every object matching the label selector (in the secret's namespace) is a zone. The zone ID is the object name and the zone DNS name is the object's `spec.rootHost`.
- The zone for a host is the matching object whose root host equals the host or is a parent domain of it. Unlike the AWS, GCP and Azure providers, a record's root host may equal the zone's root host.
- Creating or updating an endpoint adds it to, or replaces it in, `spec.endpoints` of the zone object (endpoints are matched by their external-dns endpoint key). Deleting an endpoint removes it from the list. Only `spec.endpoints` is changed, other fields of the zone object are left alone.
- Reading the records of a zone returns the contents of `spec.endpoints`.

#### Checking that it is used correctly

- An object that matches the selector but cannot be converted into a zone is skipped, and the operator logs `badly formatted zone` with the name of the object. An object that converts but has an empty root host or no endpoints is still returned as a zone and nothing is logged.
- If no object matches the label selector, or none has a root host that fits the record, the record cannot find a zone and is not published.
- A secret without a namespace, or with an invalid `ENDPOINT_GVR` or `ENDPOINT_ZONE_RECORD_LABEL` value, makes the provider fail to initialise, so the record is not reconciled and the operator logs the error.
- Reading or writing records needs a zone ID, otherwise the operator fails with `no zone id filter specified for Endpoint Provider`.
