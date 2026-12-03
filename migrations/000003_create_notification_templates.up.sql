-- NotifyKit v2 — 000003: database templates for POST /notifications.
--
-- Templates are a platform-wide, read-only catalogue shared by all projects
-- (no tenant data), so this table has no project_id. Go template syntax:
-- {{.name}} is replaced by template_vars.name of the send request.

CREATE TABLE notification_templates (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    name           TEXT        NOT NULL UNIQUE,
    email_subject  TEXT        NOT NULL DEFAULT '',
    email_html     TEXT        NOT NULL DEFAULT '',
    push_title     TEXT        NOT NULL DEFAULT '',
    push_body      TEXT        NOT NULL DEFAULT '',
    is_active      BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE notifications
    ADD COLUMN template_name TEXT  NOT NULL DEFAULT '',
    ADD COLUMN template_vars JSONB NOT NULL DEFAULT '{}'::jsonb;

-- OTP email. Variables: app_name, otp, expires_minutes. The subject must not
-- contain the code: it is also shown as the inbox title.
INSERT INTO notification_templates (name, email_subject, email_html) VALUES (
'otp_email',
'{{.app_name}} verification code',
'<!DOCTYPE html>
<html>
<head>
  <meta charset="UTF-8">
  <title>OTP Verification</title>
</head>
<body style="margin:0; padding:0; background-color:#f4f6f8; font-family:Arial, sans-serif;">
  <div style="max-width:500px; margin:40px auto; background:#ffffff; border-radius:10px; overflow:hidden; box-shadow:0 4px 12px rgba(0,0,0,0.1);">
    <div style="background:#4f46e5; padding:20px; text-align:center; color:white;">
      <h2 style="margin:0;">Your Verification Code</h2>
    </div>
    <div style="padding:30px; text-align:center;">
      <p style="font-size:16px; color:#333;">Use the OTP below to complete your verification</p>
      <div style="margin:25px 0; font-size:28px; letter-spacing:6px; font-weight:bold; color:#111;">{{.otp}}</div>
      <p style="font-size:13px; color:#777;">This OTP is valid for <b>{{.expires_minutes}} minutes</b>. Do not share it with anyone.</p>
      <div style="margin-top:30px; font-size:12px; color:#999;">If you didn&rsquo;t request this, you can ignore this email.</div>
    </div>
    <div style="background:#f0f0f0; padding:15px; text-align:center; font-size:12px; color:#666;">&copy; {{.app_name}}. All rights reserved.</div>
  </div>
</body>
</html>
');
