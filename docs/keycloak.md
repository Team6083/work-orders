# Keycloak setup

work-orders validates bearer access tokens issued by a Keycloak realm. This page
lists what to create in the realm, in the order: clients, mappers, roles, token
lifetimes, logout redirect. Replace every placeholder (`<...>`) with your values.

## Clients

| Client | Type | Purpose |
| --- | --- | --- |
| the frontend client | public, Authorization Code with PKCE (S256) | The browser frontend, which lives in a separate repository. Use the client it already has, if any. |
| `work-orders-api` | audience only | The value of `OIDC_AUDIENCE`. It is added to tokens by a mapper; no login flow is needed. Create it as a client only if you want to hang API-specific client roles on it. |

For the frontend client:

* Standard flow on, direct access grants off, implicit flow off.
* Valid redirect URIs: `https://<frontend-host>/auth/callback`.
* Valid post logout redirect URIs and web origins: `https://<frontend-host>`.
* Full scope allowed **off**. Assign only the roles needed through the dedicated scope.

## Mappers

Add these to the dedicated scope of the frontend client.

1. **Audience mapper**: included client audience `work-orders-api`, add to access token on.
   The API rejects tokens whose `aud` does not contain `OIDC_AUDIENCE` (401).
2. **Group Membership mapper**: token claim name `groups` (or the value of
   `OIDC_GROUPS_CLAIM`), **Full group path on**, add to access token on. Groups are
   identified by their full path (for example `/example/mech`). If the claim holds
   names without a leading `/`, the service matches them by equality only and logs
   a warning.
3. **User Attribute mappers** for `name_preference` and `name_order_preference`:
   user attribute and token claim name as given, claim JSON type String, add to
   access token on. Without them people's name display preferences are unknown to
   clients of this API.

The other name claims (`name`, `given_name`, `family_name`, `middle_name`,
`nickname`) come from the default `profile` client scope. All of them must be in
the access token: the service does not call the userinfo endpoint. It stores them
and returns them as the `profile` of a user; a claim that is missing, not a string
or longer than 200 characters is left out.

Roles are read from the access token: realm roles from `realm_access.roles` and
client roles from `resource_access.<client>.roles`. The default `roles` client
scope provides both.

## Roles

The service does not require specific role names; reuse existing roles and point the
configuration at them:

* `ADMIN_ROLES` (required): roles that make a user a server administrator.
* `ALLOWED_ROLES` (optional): roles that may use the service at all. Unset means
  every signed-in user may.

Use `name` for a realm role and `<client-id>:<role>` for a client role, for example
`ADMIN_ROLES=work-orders-admin,work-orders-api:admin`.

Who may do what on a workshop is managed inside the service, not in Keycloak, with
role bindings. A binding gives one or more roles (`maker`, `inspector`,
`production_manager`, `admin`) to one subject taken from the access token:

| `subjectType` | `subject` | Matches |
| --- | --- | --- |
| `group` | full group path, `/example` | members of the group and of its subgroups (`/example/mech`), not of `/examples` |
| `realm_role` | role name | tokens with the realm role |
| `client_role` | `<client-id>:<role>` | tokens with the client role |
| `user` | the user's `sub` | that user, who must have signed in once |

A group in the token that does not start with `/` only matches a subject equal to
it; bindings created through the API always use full paths.

A service account that calls this API is a caller like any other: when
`ALLOWED_ROLES` is set, give it one of those roles too.

## Systems that submit orders

Another system submits orders with `POST /api/v1/intake/work-orders` as itself,
with a token from the client credentials grant:

1. Use a confidential client of that system with service accounts enabled.
2. Add an audience mapper for `work-orders-api` to its dedicated scope.
3. Create a role for submitting, for example the client role `intake` of
   `work-orders-api`, assign it to the service account, and set
   `INTAKE_ROLES=work-orders-api:intake`. With full scope off, also add the role
   to the client's scope.
4. When `ALLOWED_ROLES` is set, assign the service account one of those roles
   too; without it every call is 403 `missing_role`.
5. Keep the default `profile` client scope on the client. A service account is
   recognised by its `preferred_username`, `service-account-<client-id>`; without
   that claim every submission is 403 `forbidden`.

Only service accounts may submit: a person with the role gets 403. The sending
system is trusted to name the requester, by their Keycloak user id (`sub`), and to
have checked that person's permissions.

## Reading partbook

Only when `PARTBOOK_BASE_URL` is set. The service calls partbook as itself, with a
token from the client credentials grant:

1. Create the confidential client `work-orders-svc` with only **Service accounts**
   enabled: standard flow, direct access grants and implicit flow off.
2. Add an audience mapper for `partbook-api` to its dedicated scope.
3. Set Full scope allowed **off**.
4. When partbook has `ALLOWED_ROLES` set, assign the service account one of those
   roles and add it to the client's scope. It only reads, so choose a role that
   grants no more.
5. Set `OIDC_SERVICE_CLIENT_ID=work-orders-svc` and `OIDC_SERVICE_CLIENT_SECRET`.

Everyone who may view work orders can search partbook's parts through this account.

## Token lifetimes and sessions

* Access token lifespan: 5 minutes.
* Revoke Refresh Token on, Refresh Token Max Reuse 0 (refresh token rotation).
* Do not request `offline_access`.
* SSO Session Idle: choose for your usage, for example 30 minutes to a few hours.

## Logout redirect

The frontend ends the session with `signoutRedirect` and a
`post_logout_redirect_uri`. Register that URL under valid post logout redirect URIs
of the frontend client.

## Service configuration

```
OIDC_ISSUER=https://<keycloak-host>/realms/<realm>
OIDC_AUDIENCE=work-orders-api
OIDC_GROUPS_CLAIM=groups
ADMIN_ROLES=<role>
```

See [configuration.md](configuration.md) for the full list.
