UPDATE attendance_quota_audit_logs SET reason = 'manual_set' WHERE reason = 'monthly_accrual';

DROP TABLE leave_conversions;
