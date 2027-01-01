namespace Shop.Domain.Auditing;

// Used as [Audited]: the file's type name never appears at the use site.
[AttributeUsage(AttributeTargets.Class)]
public sealed class AuditedAttribute : Attribute;
