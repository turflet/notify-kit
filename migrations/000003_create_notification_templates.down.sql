ALTER TABLE notifications
    DROP COLUMN IF EXISTS template_vars,
    DROP COLUMN IF EXISTS template_name;
DROP TABLE IF EXISTS notification_templates;
