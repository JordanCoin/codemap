namespace Shop.Domain.Customers;

// Trap: OrderLine has a string property called Product. That is not a use of this type.
public sealed record Product(string Sku);
