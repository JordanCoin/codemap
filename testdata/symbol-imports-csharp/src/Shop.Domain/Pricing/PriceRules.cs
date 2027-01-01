namespace Shop.Domain.Pricing;

public static class PriceRules
{
    public static Money Round(Money money) => new(Math.Round(money.Amount, 2));
}
