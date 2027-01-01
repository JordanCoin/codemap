// Parent namespace: visible in every Shop.* file with no using.
namespace Shop;

public readonly record struct Money(decimal Amount)
{
    public static Money Zero => new(0m);
    public static Money operator +(Money a, Money b) => new(a.Amount + b.Amount);
}
