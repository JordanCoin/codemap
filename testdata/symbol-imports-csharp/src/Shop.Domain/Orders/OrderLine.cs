namespace Shop.Domain.Orders;

public sealed record OrderLine(string Product, Money Price);
