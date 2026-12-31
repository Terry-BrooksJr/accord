from enum import StrEnum
from plaid import (
    Plaid,
    PlaidEnvironment,
    AsyncPlaid,
    LinkTokenCreateResponse,
    ItemPublicTokenExchangeResponse,
    SandboxPublicTokenCreateResponse,
)
from typing import List, Optional
import json
from collections.abc import Sequence
from plaid import Products, CountryCode
from accord_integrations.exceptions import AmbiguousInstitutionError

class PlaidClient:
    PLAID_BASE_URLS = {
        PlaidEnvironment.SANDBOX: "https://sandbox.plaid.com",
        PlaidEnvironment.PRODUCTION: "https://production.plaid.com",
    }

    def __init__(
        self,
        client_id: str,
        secret: str,
        environment: PlaidEnvironment,
        plaid_API_version: str = None,
        timeout: int = 30,
        num_of_retries: int = 3,
    ):
        """Configure the Plaid client for the selected environment. The client settings control API version, request timeout, and retry behavior.

        Args:
            client_id: The Plaid client identifier.
            secret: The Plaid secret.
            environment: The Plaid environment to use.
            plaid_API_version: The Plaid API version, or None to use the default version.
            timeout: The request timeout in seconds.
            num_of_retries: The maximum number of request retries.

        Returns:
            None.
        """
        self._client_id = client_id
        self._secret = secret
        self._environment = environment
        self._api_version = (
            "2020-09-14" if plaid_API_version is None else plaid_API_version
        )
        self._timeout = 30 if timeout == 30 else timeout
        self._retry_limit = 3 if num_of_retries == 3 else num_of_retries
        self._client = AsyncPlaid(
            client_id=self._client_id,
            secret=self._secret,
            environment=self._enviornment,
            version=self._api_version,
            timeout=self._timeout,
            max_retries=self._retry_limit,
        )

    async def _get_institution_id(
        self,
        institution_name: str,
        products: Sequence[Products] = None,
        country_codes: Sequence[CountryCode] = None,
    ) -> Optional[str]:
        """Find the identifier for a financial institution by name. Return None when no matching institution is found.

        Args:
            institution_name: The name of the institution to search for.
            products: The Plaid products to use when searching.
            country_codes: The country codes to include in the search.

        Returns:
            The institution identifier, or None if no institution is found.

        Raises:
            AmbiguousInstitutionError: If the search returns multiple institutions.
        """
        if products is None:
            products = ["transactions"]
        if country_codes is None:
            country_codes = ["US"]
        response = await self._client.institutions.search(
                query=institution_name, products=products, country_codes=country_codes
            )
        institutions = (
            response.get("institutions", []) if isinstance(response, dict) else []
        )
        if not institutions:
            return None
        if len(institutions) > 1:
            raise AmbiguousInstitutionError(f"Single Insitution Not Found. Found {len(institutions)} options.")  
        for institution in institutions:
            if not isinstance(institution, dict):
                return None
            return institution.get("institution_id")

    async def create_link_token(
        self,
        user_id: str,
    ) -> LinkTokenCreateResponse:
        """Create a link token for a user to begin a Plaid Link session. The token enables the user to connect a financial institution through the Plaid workflow.

        Args:
            user_id: The identifier of the user creating the Link session.

        Returns:
            The Link token response returned by Plaid.
        """
        raise NotImplementedError

    async def exchange_public_token(
        self,
        public_token: str,
    ) -> ItemPublicTokenExchangeResponse:
        """Exchange a public token for the associated Plaid item credentials. The response contains the credentials needed to access the item.

        Args:
            public_token: The public token to exchange.

        Returns:
            The response containing the item's access credentials.
        """
        return await self._client.item.exchange_public_token(
                public_token=public_token
    
        )

    async def create_sandbox_public_token(
        self,
        institution_id: str,
    ) -> str:
        """Create a sandbox public token for a financial institution. The token can be used to simulate connecting an account in Plaid Link.

        Args:
            institution_id: The identifier of the institution to connect.

        Returns:
            The sandbox public token.
        """
        pt_response = await self._client.sandbox.create_public_token(
            institution_id=institution_id,
            initial_products=["transactions"],
        )
        return pt_response.public_token
