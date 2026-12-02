CREATE RANGE INDEX oauth_used_refresh_grant IF NOT EXISTS FOR (u:OAuthUsedRefresh) ON (u.grantID);
